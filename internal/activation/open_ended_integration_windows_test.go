//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

const openEndedFixtureTarget = "refs/heads/agent-harness/open-ended-fixture"

func checkReboundValidatorFixtureCandidate(t *testing.T, ctx context.Context, control *productiveTaskObserver, workspace, base, request, want string) store.IntegrationCandidate {
	t.Helper()
	var response struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": request, "left_workspace_id": workspace, "target_revision": base,
	}, &response); err != nil || response.Candidate.State != "READY" {
		t.Fatalf("prepare rebound validator integration: %+v, %v", response, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_check", map[string]string{
		"candidate_id": response.Candidate.ID, "candidate_revision": response.Candidate.Revision,
	}, &response); err != nil || response.Candidate.State != want {
		t.Fatalf("expected integration state %s: %+v, %v", want, response, err)
	}
	return response.Candidate
}

func rejectReboundValidatorFixtureIntegration(t *testing.T, ctx context.Context, grant store.CoordinatorGrant, control *productiveTaskObserver, root string, rejected store.WorkspaceArtifactCapture) {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("rebound validator fixture Git command failed: %s, %v", out, err)
		}
		return strings.TrimSpace(string(out))
	}
	target := git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false",
		"commit-tree", grant.WorkspacePrepareBase+"^{tree}", "-p", grant.WorkspacePrepareBase, "-m", "Advanced fixture target")
	git("update-ref", grant.IntegrationTarget, target)
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") != "rebound-explicit" {
		checkReboundValidatorFixtureCandidate(t, ctx, control, rejected.WorkspaceID, target, "rejected-workflow-input", "REJECTED")
	}
}

func checkReboundValidatorFixtureIntegration(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver,
	root string, corrected store.WorkspaceArtifactCapture, closeout store.CaptureRepairCloseout, reviewer captureReviewRun,
) {
	t.Helper()
	teams, err := db.CoordinatorTeams(grant)
	if err != nil || len(teams.Teams) != 1 || len(teams.Teams[0].Stages) != 2 || closeout.ReviewIntegrationTarget != grant.IntegrationTarget {
		t.Fatalf("protected closeout did not pin the rebound validator's target: %+v, %+v, %v", closeout, teams, err)
	}
	validator := teams.Teams[0].Stages[1]
	var planning struct {
		Work store.FreshWork `json:"fresh_work"`
	}
	block := store.FreshWorkBlock{TaskID: validator.TaskID, Cause: "REPAIR_INTEGRATION_REQUIRED",
		RepairTaskID: corrected.TaskID, IntegrationTargetRef: grant.IntegrationTarget}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &planning); err != nil ||
		!slices.Contains(planning.Work.Blocked, block) {
		t.Fatalf("fresh work did not identify the exact pending repair integration: %+v, %v", planning.Work, err)
	}
	target, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "rev-parse", grant.IntegrationTarget).Output()
	if err != nil {
		t.Fatal(err)
	}
	candidate := checkReboundValidatorFixtureCandidate(t, ctx, control, corrected.WorkspaceID,
		strings.TrimSpace(string(target)), "replacement-workflow-input", "VERIFIED")
	if candidate.Revision == corrected.Revision {
		t.Fatal("fixture requires a distinct combined revision")
	}
	args := []string{"integration", "promote", "--project-root", root, "--git", grant.ArtifactGitExecutable,
		"--id", candidate.ID, "--target", candidate.TargetRef, "--base", candidate.TargetRevision, "--revision", candidate.Revision,
		"--confirm-exclusive-git-custody", "--confirm"}
	args = append(args, openEndedFixtureCheckFlags()...)
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "rebound-explicit" {
		if out, err := exec.CommandContext(ctx, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), args...).CombinedOutput(); err == nil ||
			!strings.Contains(string(out), "requires every approved named check exactly once") {
			t.Fatalf("protected promotion accepted an omitted executable integration check: %s, %v", out, err)
		}
		args = append(args, "--passed-git-check", "integrated-batch")
	}
	if out, err := exec.CommandContext(ctx, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), args...).CombinedOutput(); err != nil {
		t.Fatalf("promote the exact corrected integration: %s, %v", out, err)
	}
	var snapshot store.Workspace
	snapshotArgs := map[string]string{
		"request_id": "rebound-validator-snapshot", "source_workspace_id": corrected.WorkspaceID, "review_task_id": validator.TaskID,
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err == nil ||
		!strings.Contains(err.Error(), "requires its exact accepted artifact revision") {
		t.Fatalf("promotion alone released the exact validator snapshot: %+v, %v", snapshot, err)
	}
	var accepted store.IntegrationAcceptance
	accept := map[string]string{"candidate_id": candidate.ID, "candidate_revision": candidate.Revision}
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", accept, &accepted); err != nil ||
		accepted.LeftEvidence != closeout.EvidenceID || accepted.Revision != candidate.Revision {
		t.Fatalf("integration did not retain the original repair acceptance: %+v, %v", accepted, err)
	}
	var replay store.IntegrationAcceptance
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", accept, &replay); err != nil || replay != accepted {
		t.Fatalf("integration replay changed repair evidence: %+v, %v", replay, err)
	}
	var retired WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{
		"reservation_id": reviewer.ReservationID,
	}, &retired); err != nil || retired.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("retire the accepted repair reviewer: %+v, %v", retired, err)
	}
	original, err := db.Workspace(grant.ProjectID, reviewer.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	var cleanup struct{ State string }
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{
		"workspace_id": original.ID, "expected_version": original.Version,
	}, &cleanup); err != nil || cleanup.State != "REMOVED" {
		t.Fatalf("remove the accepted repair snapshot: %+v, %v", cleanup, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err != nil ||
		snapshot.BaseRevision != candidate.Revision || snapshot.State != "READY" {
		t.Fatalf("validator did not bind the accepted combined revision: %+v, %v", snapshot, err)
	}
	var launched struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", map[string]any{
		"request_id": "rebound-validator-launch", "workspace_id": snapshot.ID, "task_id": validator.TaskID, "expected_version": validator.Version,
	}, &launched); err != nil || launched.Turn == "" || launched.Reservation.State != store.NativeWorkerObserved {
		t.Fatalf("launch validator on accepted combined revision: %+v, %v", launched, err)
	}
	t.Logf("rebound validator turn %s pins promoted combined revision %s and retains prior acceptance %s", launched.Turn, candidate.Revision, closeout.EvidenceID)
}

func openEndedFixtureRecipe(t *testing.T, codex string, manifest Manifest) []string {
	t.Helper()
	digest := func(path string) string {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, f); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", hash.Sum(nil))
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	parent := filepath.Join(filepath.Dir(manifest.ProjectRoot), "ck")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	script := "$ErrorActionPreference='Stop'; $dir=$env:AGENT_HARNESS_CHECK_SNAPSHOT; $source=[IO.File]::ReadAllText([IO.Path]::Combine($dir,'calculator.go')); if ($source.Contains('return a + b') -and [IO.File]::Exists([IO.Path]::Combine($dir,'calculator_test.go')) -and [IO.File]::Exists([IO.Path]::Combine($dir,'totals.go')) -and [IO.File]::Exists([IO.Path]::Combine($dir,'calculator-usage.md'))) { exit 0 }; exit 7"
	if mixedOpenEndedFixture() {
		peer := "$peer=[IO.File]::ReadAllText([IO.Path]::Combine($dir,'integration-peer.txt')); if ($peer -cne ('Independent integration fixture.'+[char]10)) { exit 7 }; exit 0"
		guide := "$guide=[IO.Path]::Combine($dir,'GUIDE.md'); if ([IO.File]::Exists($guide) -and -not ([IO.File]::ReadAllText($guide).Contains('adds 13 and -6 to get 7'))) { exit 7 }; exit 0"
		script = strings.Replace(script, "exit 0", peer, 1)
		script = strings.Replace(script, "exit 0", guide, 1)
	}
	data := store.Marshal(map[string]any{
		"codex": codex, "codex_sha256": digest(codex), "executable": exe, "executable_sha256": digest(exe),
		"args": []string{"-NoProfile", "-NonInteractive", "-Command", script}, "timeout_ms": 15000,
		"failure_exit_code": 7, "snapshot_root": parent,
	})
	// Use the private lab parent. Recipe custody stays outside the repository.
	path := filepath.Join(filepath.Dir(manifest.ProjectRoot), "recipe.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return []string{"--integration-target", openEndedFixtureTarget, "--allow-integration-acceptance",
		"--integration-recipe", path, "--confirm-integration-snapshot-custody"}
}

func checkOpenEndedFixtureIntegration(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, predecessorReview captureReviewRun, validatorTask string,
) {
	t.Helper()
	harness, root := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), binding.Manifest.ProjectRoot
	git := func(args ...string) string {
		t.Helper()
		result, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("disposable Git operation %v: %v\n%s", args, err, result)
		}
		return strings.TrimSpace(string(result))
	}
	base := grant.WorkspacePrepareBase
	tree := git("rev-parse", base+"^{tree}")
	advance := func(parent, message string) string {
		return git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false",
			"commit-tree", tree, "-p", parent, "-m", message)
	}
	target := advance(base, "Independent fixture target advance")
	git("update-ref", openEndedFixtureTarget, target)

	prepare := func(request, target string) store.IntegrationCandidate {
		t.Helper()
		var prepared struct{ Candidate store.IntegrationCandidate }
		if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
			"request_id": request, "left_workspace_id": capture.WorkspaceID, "target_revision": target,
		}, &prepared); err != nil || prepared.Candidate.State != "READY" || prepared.Candidate.Revision == capture.Revision {
			t.Fatalf("prepare a distinct combined revision: %+v, %v", prepared, err)
		}
		return prepared.Candidate
	}
	check := func(c store.IntegrationCandidate, revision string) error {
		var result map[string]any
		return callProductiveCoordinator(ctx, control, "coordinator_integration_check", map[string]string{
			"candidate_id": c.ID, "candidate_revision": revision,
		}, &result)
	}
	promote := func(c store.IntegrationCandidate, checks ...string) ([]byte, error) {
		args := []string{"integration", "promote", "--project-root", root, "--git", grant.ArtifactGitExecutable,
			"--id", c.ID, "--target", c.TargetRef, "--base", c.TargetRevision, "--revision", c.Revision,
			"--confirm-exclusive-git-custody", "--confirm"}
		return exec.CommandContext(ctx, harness, append(args, checks...)...).CombinedOutput()
	}
	first := prepare("open-ended-drift", target)
	manual := exec.CommandContext(ctx, harness, "integration", "verify", "--project-root", root,
		"--git", grant.ArtifactGitExecutable, "--id", first.ID, "--revision", first.Revision, "--pass", "--evidence", "fixture-manual-verdict", "--confirm")
	if output, err := manual.CombinedOutput(); err == nil || !strings.Contains(string(output), "current pinned recipe") {
		t.Fatalf("manual PASS replaced the required integration check: %v\n%s", err, output)
	}
	if current, found, err := db.IntegrationCandidate(grant.ProjectID, first.ID); err != nil || !found || current != first {
		t.Fatalf("failed manual verification changed the ready candidate: %+v, %v", current, err)
	}
	if lease, err := db.ReserveIntegrationCheckExecution(first, strings.Repeat("a", 64), root, nil); err == nil ||
		lease != "" || !strings.Contains(err.Error(), "current pinned recipe") {
		t.Fatalf("unscoped verification reserved an open-ended check: %q, %v", lease, err)
	}
	if err := check(first, capture.Revision); err == nil {
		t.Fatal("combined verification accepted the source revision")
	}
	if err := check(first, first.Revision); err != nil {
		t.Fatal(err)
	}
	newTarget := advance(target, "Advance the target after check")
	git("update-ref", openEndedFixtureTarget, newTarget, target)
	if output, err := promote(first, openEndedFixtureCheckFlags()...); err != nil || !strings.Contains(string(output), "STALE") {
		t.Fatalf("promotion without exact target failed to preserve stale disposition: %v\n%s", err, output)
	}
	if actual := git("rev-parse", openEndedFixtureTarget); actual != newTarget {
		t.Fatalf("stale promotion moved the target to %s", actual)
	}
	c := prepare("open-ended-combined", newTarget)
	if c.Revision == first.Revision {
		t.Fatal("new target reused a verified revision")
	}
	if err := check(c, c.Revision); err != nil {
		t.Fatal(err)
	}
	verifyOpenEndedBatchFiles(t, ctx, false, func(path string) ([]byte, error) {
		return exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "show", c.Revision+":"+path).Output()
	})
	if output, err := promote(c); err == nil {
		t.Fatalf("generic promotion bypassed protected open-ended verification: %s", output)
	}
	if output, err := promote(c, "--passed-git-check", "wrong-check"); err == nil {
		t.Fatalf("promotion accepted a different behavioral check: %s", output)
	}
	if output, err := promote(c, openEndedFixtureCheckFlags()...); err != nil {
		t.Fatalf("protected promotion: %v\n%s", err, output)
	}
	var direct map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
		"task_id": capture.TaskID, "expected_version": capture.TaskVersion, "revision": capture.Revision,
	}, &direct); err == nil {
		t.Fatal("direct acceptance consumed the original handoff after protected promotion")
	}
	accept := func() (store.IntegrationAcceptance, error) {
		var result store.IntegrationAcceptance
		err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", map[string]string{
			"candidate_id": c.ID, "candidate_revision": c.Revision,
		}, &result)
		return result, err
	}
	for _, ref := range []string{capture.Ref, c.Ref(), c.TargetRef} {
		pinned := git("rev-parse", ref)
		git("update-ref", ref, newTarget, pinned)
		if result, err := accept(); err == nil {
			t.Fatalf("accepted combined content after %s drifted: %+v", ref, result)
		}
		git("update-ref", ref, pinned, newTarget)
	}
	firstAcceptance, err := accept()
	if err != nil || firstAcceptance.Revision != c.Revision || firstAcceptance.LeftEvidence == "" {
		t.Fatalf("accept exact combined revision: %+v, %v", firstAcceptance, err)
	}
	if replay, err := accept(); err != nil || replay != firstAcceptance {
		t.Fatalf("integration replay changed the recorded evidence: %+v, %v", replay, err)
	}

	_, linked, err := db.CoordinatorIntegrationAcceptance(grant, c.ID, c.Revision)
	if err != nil || linked != firstAcceptance {
		t.Fatalf("read back durable combined acceptance: %+v, %v", linked, err)
	}
	checkOpenEndedFixtureSuccessor(t, ctx, binding, db, grant, control, capture, predecessorReview, c, firstAcceptance, validatorTask)
	var retainedGraph store.TaskNeighborhood
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_neighborhood", map[string]any{
		"task_id": validatorTask, "direction": "inputs", "depth": 1,
	}, &retainedGraph); err != nil || retainedGraph.Truncated {
		t.Fatalf("read completed task neighborhood after cleanup: %+v, %v", retainedGraph, err)
	}
	producer := "task:" + capture.TaskID
	var linkedPredecessor, linkedEvidence bool
	for _, edge := range retainedGraph.Edges {
		linkedPredecessor = linkedPredecessor || (edge.Relation == "DEPENDS_ON" && edge.From == "task:"+validatorTask && edge.To == producer)
		linkedEvidence = linkedEvidence || (edge.Relation == "ACCEPTED_WITH" && edge.From == producer &&
			edge.To == "evidence:"+firstAcceptance.LeftEvidence && edge.Revision == c.Revision)
	}
	if !linkedPredecessor || !linkedEvidence {
		t.Fatalf("completed mission lost exact accepted predecessor evidence: %+v", retainedGraph)
	}

	checkCoordinatorAcceptedOpenEndedFiles(t, ctx, control, capture, firstAcceptance)

	if replay, err := accept(); err != nil || replay != firstAcceptance {
		t.Fatalf("integration replay after cleanup and completion changed evidence: %+v, %v", replay, err)
	}

	t.Log("Anonymous writer and reviewer fixture reached protected combined promotion, integration acceptance and exact replay after target drift required fresh verification.")
}

func checkOpenEndedFixtureSuccessor(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, capture store.WorkspaceArtifactCapture,
	predecessorReview captureReviewRun, integrated store.IntegrationCandidate, accepted store.IntegrationAcceptance, validatorTask string,
) {
	t.Helper()
	retireDeliveryReviewer(t, ctx, control, predecessorReview)
	writer := retireDeliveryWriter(t, ctx, db, grant, control, capture)
	review := launchDeliveryValidator(t, ctx, control, capture, integrated.Revision, validatorTask, predecessorReview.Assignment.SessionID, writer)
	snapshot, assignment := review.Workspace, review.Assignment
	verifyOpenEndedBatchFixture(t, ctx, snapshot.Directory, false)
	checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, "calculator_test.go"), openEndedCalculatorTest)
	report, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: assignment, QueueID: review.TurnID, OutboxID: review.OutboxID,
		Payload: "Disposable validator fixture", Kind: store.IndependentReviewGate, Outcome: "PASS",
		ReviewText: "The retained combined source passed independent integer and batch sum tests after workspace cleanup. The usage example matches the checked behavior.",
	})
	if err != nil {
		t.Fatal(err)
	}
	proof, err := db.CoordinatorNativeReviewArtifact(grant, validatorTask, report["review_artifact_id"])
	if err != nil || proof.SnapshotRevision != integrated.Revision || proof.SnapshotCapture == nil ||
		proof.SnapshotCapture.SHA256 != capture.SHA256 {
		t.Fatalf("validator report lost evidence relationships: %+v, %v", proof, err)
	}
	stopCaptureFixtureTurn(t, ctx, grant, control, snapshot, review.ReservationID, assignment.SessionID, review.TurnID, "coordinator_interrupt_reviewer")
	var receipt map[string]string
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_capture_review", map[string]string{
		"reservation_id": review.ReservationID, "evidence_id": proof.EvidenceID,
	}, &receipt); err != nil || receipt["settled_turn_id"] != review.TurnID {
		t.Fatalf("settle exact validator turn: %+v, %v", receipt, err)
	}
	attester := core.NewID()
	if err := db.EnrollSessionForProjectRole(attester, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	harness := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
	approval := []string{"task", "approve-review", "--project-root", binding.Manifest.ProjectRoot,
		"--git", grant.ArtifactGitExecutable, "--task", validatorTask, "--expected-version", fmt.Sprint(proof.Version),
		"--reviewer", attester, "--revision", integrated.Revision, "--evidence", proof.EvidenceID, "--review-sha256", proof.SHA256,
		"--submitted-artifact", "--explanation", "Fixture attestation after independent verification of retained source",
		"--confirm"}
	if output, err := exec.CommandContext(ctx, harness, append(approval, openEndedFixtureCheckFlags()...)...).CombinedOutput(); err != nil {
		t.Fatalf("approve exact combined validator report: %v\n%s", err, output)
	}
	retireDeliveryReviewer(t, ctx, control, review)
	checkAcceptedOpenEndedWriterInput(t, ctx, binding, db, grant, control, capture, accepted)
	completeDeliveryMission(t, ctx, control)
	t.Log("A fresh software v2 validator read the exact combined revision after source cleanup, then settled, retired, and completed the disposable mission.")
}
func retireDeliveryReviewer(t *testing.T, ctx context.Context, control *productiveTaskObserver, review captureReviewRun) {
	t.Helper()
	args := map[string]string{
		"reservation_id": review.ReservationID,
	}
	var retired WorkerStatus
	err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", args, &retired)
	if err == nil && canRecheckSnapshotArchive(retired) {
		t.Logf("rechecking the reviewer archive after %s", retired.Observation.Reason)
		select {
		case <-ctx.Done():
			t.Fatal("trial expired before reviewer archive reconciliation")
		case <-time.After(250 * time.Millisecond):
		}
		// The first call either stopped during read-only activity checks or
		// reserved the archive. The durable reservation fences a second write.
		retired = WorkerStatus{}
		err = callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", args, &retired)
	}
	if err != nil || retired.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("retire exact reviewer: %+v, native observation: %s, error: %v", retired, store.Marshal(retired.Observation), err)
	}
	var removed store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{
		"workspace_id": review.Workspace.ID, "expected_version": review.Workspace.Version,
	}, &removed); err != nil || removed.State != "REMOVED" {
		t.Fatalf("remove exact archived review snapshot: %+v, %v", removed, err)
	}
	if _, err := os.Lstat(review.Workspace.Directory); !os.IsNotExist(err) {
		t.Fatalf("retired review snapshot directory must be absent: %v", err)
	}
}

func canRecheckSnapshotArchive(status WorkerStatus) bool {
	if status.Execution != "ARCHIVE_UNCONFIRMED" || status.Observation == nil || status.Observation.State != nativecontrol.Unknown {
		return false
	}
	switch status.Observation.Reason {
	case "archive_write_unconfirmed", "archive_readback_unconfirmed", "archived_snapshot_reviewer_turn_unconfirmed", "prior_archive_attempt_unconfirmed",
		"native_archive_queue_unconfirmed", "native_archive_background_terminals_unconfirmed":
		return true
	default:
		return false
	}
}

func TestSnapshotArchiveRecheckRequiresEligibleObservation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  nativecontrol.State
		reason string
		want   bool
	}{
		{"lost write acknowledgement", nativecontrol.Unknown, "archive_write_unconfirmed", true},
		{"archive readback incomplete", nativecontrol.Unknown, "archive_readback_unconfirmed", true},
		{"archived history incomplete", nativecontrol.Unknown, "archived_snapshot_reviewer_turn_unconfirmed", true},
		{"prior attempt already spent", nativecontrol.Unknown, "prior_archive_attempt_unconfirmed", true},
		{"preflight listing unavailable", nativecontrol.Unknown, "archived_worker_listing_unconfirmed", false},
		{"preflight queue unavailable", nativecontrol.Unknown, "native_archive_queue_unconfirmed", true},
		{"preflight terminal list unavailable", nativecontrol.Unknown, "native_archive_background_terminals_unconfirmed", true},
		{"preflight outstanding activity", nativecontrol.Unknown, "native_archive_outstanding_activity", false},
		{"wrong settled turn", nativecontrol.Mismatch, "archived_settled_turn_mismatch", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := WorkerStatus{Execution: "ARCHIVE_UNCONFIRMED", Observation: &nativecontrol.Inspection{State: tc.state, Reason: tc.reason}}
			if got := canRecheckSnapshotArchive(status); got != tc.want {
				t.Fatalf("got reconciliation eligibility %t, want %t", got, tc.want)
			}
		})
	}
}

func retireDeliveryWriter(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture,
) string {
	t.Helper()
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil {
		t.Fatal(err)
	}
	var writer NativeAssignmentStatus
	for _, assignment := range inventory.Assignments {
		if assignment.WorkspaceID == capture.WorkspaceID && assignment.AssignmentID == capture.AssignmentID {
			writer = assignment
			break
		}
	}
	if !writer.ArchiveRequired || writer.SettledTurnID == "" {
		t.Fatalf("source archive inventory lost the exact settled writer: %+v", inventory)
	}
	sourceWorkspace, err := db.Workspace(grant.ProjectID, capture.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	var retired struct {
		WorkerStatus
		Cleanup struct{ State string } `json:"workspace_cleanup"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_completed_managed_writer", map[string]any{
		"reservation_id": writer.ReservationID, "cleanup_workspace": true,
	}, &retired); err != nil || retired.Execution != "OBSERVED_ARCHIVED" || retired.Cleanup.State != "REMOVED" {
		t.Fatalf("retire and clean the exact integrated writer: %+v, native observation: %s, error: %v", retired, store.Marshal(retired.Observation), err)
	}
	if _, err := os.Lstat(sourceWorkspace.Directory); !os.IsNotExist(err) {
		t.Fatalf("retired writer directory must be absent: %v", err)
	}
	return writer.NativeSessionID
}

func launchDeliveryValidator(t *testing.T, ctx context.Context, control *productiveTaskObserver,
	capture store.WorkspaceArtifactCapture, revision, validatorTask, previousReviewer, previousWriter string,
) captureReviewRun {
	t.Helper()
	var next struct {
		Work store.FreshWork `json:"fresh_work"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &next); err != nil ||
		len(next.Work.Tasks) != 1 || next.Work.Tasks[0].TaskID != validatorTask || next.Work.Tasks[0].SourceWorkspaceID != capture.WorkspaceID ||
		next.Work.Tasks[0].BaseRevision != revision {
		t.Fatalf("expected the software v2 validator to select the retained combined revision: %+v, %v", next.Work, err)
	}
	var snapshot store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", map[string]string{
		"request_id": "delivery-validator-snapshot", "source_workspace_id": capture.WorkspaceID, "review_task_id": validatorTask,
	}, &snapshot); err != nil || snapshot.State != "READY" || snapshot.BaseRevision != revision {
		t.Fatalf("prepare validator snapshot after writer cleanup: %+v, %v", snapshot, err)
	}
	var launch struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		Turn        string `json:"started_turn_id"`
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", map[string]any{
		"request_id": "delivery-validator-launch", "workspace_id": snapshot.ID, "task_id": validatorTask,
		"expected_version": next.Work.Tasks[0].ExpectedVersion,
	}, &launch); err != nil || launch.Turn == "" || launch.Reservation.NativeSessionID == previousReviewer ||
		launch.Reservation.NativeSessionID == previousWriter {
		t.Fatalf("fresh independent validator failed to start: %+v, %v", launch, err)
	}
	assignment := core.Assignment{ID: launch.Delivery["assignment_id"], TaskID: validatorTask, SessionID: launch.Reservation.NativeSessionID, Generation: launch.Generation}
	return captureReviewRun{Workspace: snapshot, Assignment: assignment, ReservationID: launch.Reservation.ID, TurnID: launch.Turn, OutboxID: launch.Delivery["outbox_id"]}
}

func completeDeliveryMission(t *testing.T, ctx context.Context, control *productiveTaskObserver) {
	t.Helper()
	var view struct {
		Version  int                   `json:"mission_version"`
		Progress store.MissionProgress `json:"mission_progress"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil {
		t.Fatal(err)
	}
	var completed map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_mission_complete", map[string]int{
		"expected_version": view.Version,
	}, &completed); err != nil || completed["completion_state"] != core.MissionCompleted {
		t.Fatalf("complete the disposable mission after exact retirement and cleanup: %+v, %v (prior progress %+v)", completed, err, view.Progress)
	}
}

func isOpenEndedBatchFixture(mode string) bool {
	return mode == freshOpenEndedIntegration || mode == freshOpenEndedRepair
}

func fixtureObjective(mode string) string {
	if isOpenEndedBatchFixture(mode) {
		return "Provide Add for two signed integers and Sum for a batch. Empty batches return zero. Use separate source files, test negative and empty inputs, and document the usage example."
	}
	return "Exercise task-first execution on a disposable runtime."
}

func openEndedFixtureCheckFlags() []string {
	flags := []string{"--passed-git-check", "integer-sum"}
	if isOpenEndedBatchFixture(os.Getenv(freshWriterProbe)) {
		flags = append(flags, "--passed-git-check", "batch-sum")
	}
	return flags
}

func writeOpenEndedBatchFixture(t *testing.T, dir string) {
	t.Helper()
	const totals = "package calculator\n\n// Sum adds every value, returning zero for an empty batch.\nfunc Sum(values []int) int {\n total := 0\n for _, value := range values { total = Add(total, value) }\n return total\n}\n"
	const tests = "package calculator\n\nimport \"testing\"\n\nfunc TestBatch(t *testing.T) { if Sum([]int{-4, 7, -1}) != 2 || Sum(nil) != 0 { t.Fatal(\"unexpected batch sum\") } }\n"
	const guide = "# Summing a batch\n\nUse Sum([]int{-4, 7, -1}) to return 2. An empty slice returns zero. Use Add for two integers.\n"
	for path, content := range map[string]string{"totals.go": totals, "totals_test.go": tests, "calculator-usage.md": guide} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func verifyOpenEndedBatchFixture(t *testing.T, ctx context.Context, dir string, expectFailedAdd bool) {
	t.Helper()
	verifyOpenEndedBatchFiles(t, ctx, expectFailedAdd, func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(dir, path))
	})
}

func verifyOpenEndedBatchFiles(t *testing.T, ctx context.Context, expectFailedAdd bool, read func(string) ([]byte, error)) {
	t.Helper()
	dir := t.TempDir()
	for _, path := range []string{"calculator.go", "totals.go"} {
		body, err := read(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, path), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	guide, err := read("calculator-usage.md")
	if err != nil || !strings.Contains(string(guide), "Sum([]int{-4, 7, -1})") {
		t.Fatalf("independent verification requires the documented example: %v", err)
	}
	const tests = `package calculator

import "testing"

func TestBehavior(t *testing.T) {
	if got := Add(13, -6); got != 7 {
		t.Fatalf("Add(13, -6) = %d, want 7", got)
	}
	if Sum(nil) != 0 || Sum([]int{-4, 7, -1}) != 2 || Sum([]int{-5, -3}) != -8 {
		t.Fatal("incorrect batch behavior")
	}
}`
	if err := os.WriteFile(filepath.Join(dir, "independent_test.go"), []byte(tests), 0600); err != nil {
		t.Fatal(err)
	}
	check := exec.CommandContext(ctx, "go", "test", "-count=1", "calculator.go", "totals.go", "independent_test.go")
	check.Dir = dir
	check.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
	output, err := check.CombinedOutput()
	if expectFailedAdd {
		if err == nil || !strings.Contains(string(output), "Add(13, -6) = 19, want 7") {
			t.Fatalf("expected the observed addition defect: %v\n%s", err, output)
		}
		t.Log("Independent check observed Add(13, -6) = 19 on the original snapshot; expected 7.")
	} else if err != nil {
		t.Fatalf("independent batch behavior: %v\n%s", err, output)
	}
}

func checkAcceptedOpenEndedWriterInput(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, source store.WorkspaceArtifactCapture, acceptance store.IntegrationAcceptance,
) {
	t.Helper()
	const outputPath = "prerequisite-check.txt"
	const outputBytes = "Read the accepted calculator inputs.\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(outputBytes)))
	profile := store.AgentDefinitionRef{Name: "implementation-engineer", Version: 1}
	artifact := store.TeamStageArtifact{Path: outputPath, ExpectedSHA256: digest}
	task, err := db.CoordinatorAdmitTaskWithArtifact(grant, "read-accepted-open-git", "Read the retained prerequisite and report completion.",
		store.CommittedArtifactGate, core.RoleImplementation, []string{source.TaskID}, "", &profile, &artifact)
	if err != nil || task.State != core.Ready {
		t.Fatalf("expected ordinary successor ready after accepted integration: %+v, %v", task, err)
	}
	var work store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{
		"request_id": "retained-input-consumer-worktree",
	}, &work); err != nil || work.State != "READY" || work.BaseRevision == acceptance.Revision {
		t.Fatalf("prepare a fresh consumer at the original base: %+v, %v", work, err)
	}
	var launch struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		Turn        string `json:"started_turn_id"`
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", map[string]any{
		"request_id": "retained-input-consumer-launch", "workspace_id": work.ID, "task_id": task.ID, "expected_version": task.Version,
	}, &launch); err != nil || launch.Turn == "" {
		t.Fatalf("launch fresh consumer: %+v, %v", launch, err)
	}
	a := core.Assignment{ID: launch.Delivery["assignment_id"], TaskID: task.ID, SessionID: launch.Reservation.NativeSessionID, Generation: launch.Generation}
	mcp, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, true)
	if err != nil {
		t.Fatal(err)
	}
	defer mcp.conn.CloseNow()
	mcp.threadID = a.SessionID
	inputs := map[string]string{"project_id": grant.ProjectID, "task_id": a.TaskID, "session_id": a.SessionID, "assignment_id": a.ID,
		"generation": fmt.Sprint(a.Generation), "outbox_id": launch.Delivery["outbox_id"], "prerequisite_git_evidence_id": acceptance.LeftEvidence}
	var blob store.CommittedPrerequisite
	if err := callProductiveMCP(ctx, mcp, "agent_harness", "task_delivery_status", inputs, &blob); err == nil {
		t.Fatal("open-ended input read did not require an exact path")
	}
	manifest, err := source.OpenEndedMeasurement()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range manifest.Files {
		if _, err := os.Lstat(filepath.Join(work.Directory, filepath.FromSlash(file.Path))); !os.IsNotExist(err) {
			t.Fatalf("consumer checkout unexpectedly contains %s: %v", file.Path, err)
		}
		inputs["prerequisite_git_path"] = file.Path
		err := callProductiveMCP(ctx, mcp, "agent_harness", "task_delivery_status", inputs, &blob)
		body, decodeErr := base64.StdEncoding.DecodeString(blob.Base64)
		if err != nil || decodeErr != nil || blob.Revision != acceptance.Revision || blob.EvidenceID != acceptance.LeftEvidence ||
			blob.TaskID != source.TaskID || blob.SHA256 != file.SHA256 || blob.Path != file.Path ||
			int64(len(body)) != file.Size || fmt.Sprintf("%x", sha256.Sum256(body)) != file.SHA256 {
			t.Fatalf("retained worker input %s differs from exact measured bytes: %+v, %v", file.Path, blob, err)
		}
	}
	inputs["prerequisite_git_path"] = "../calculator.go"
	if err := callProductiveMCP(ctx, mcp, "agent_harness", "task_delivery_status", inputs, &blob); err == nil {
		t.Fatal("worker read outside the measured file paths")
	}
	inputs["prerequisite_git_path"] = manifest.Files[0].Path
	inputs["outbox_id"] = core.NewID()
	if err := callProductiveMCP(ctx, mcp, "agent_harness", "task_delivery_status", inputs, &blob); err == nil {
		t.Fatal("worker read accepted input under an unrelated outbox")
	}
	t.Logf("Fresh writer read all %d measured files from the exact accepted combined revision after producer cleanup.", len(manifest.Files))
	stopCaptureFixtureTurn(t, ctx, grant, control, work, launch.Reservation.ID, a.SessionID, launch.Turn, "coordinator_interrupt_writer")
	if err := os.WriteFile(filepath.Join(work.Directory, outputPath), []byte(outputBytes), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: a, OutboxID: launch.Delivery["outbox_id"],
		QueueID: launch.Turn, Payload: "Fixture successor acknowledgement after the observed interruption.", Kind: store.CommittedArtifactGate,
		Outcome: "UNKNOWN", Digest: "sha256:" + digest}); err != nil {
		t.Fatal(err)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var capture store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": work.ID, "task_id": a.TaskID, "expected_version": target.Version,
	}, &capture); err != nil || capture.SHA256 != digest || capture.State != "PRESERVED" {
		t.Fatalf("capture known-answer successor output: %+v, %v", capture, err)
	}
	acceptKnownFixtureConsumer(t, ctx, binding, grant, control, capture, acceptance.Revision)
	retireDeliveryWriter(t, ctx, db, grant, control, capture)
}

func acceptKnownFixtureConsumer(t *testing.T, ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, base string,
) {
	t.Helper()
	var prepared struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": "retained-input-consumer-integration", "left_workspace_id": capture.WorkspaceID, "target_revision": base,
	}, &prepared); err != nil || prepared.Candidate.State != "READY" {
		t.Fatalf("prepare integration of the accepted-input consumer: %+v, %v", prepared, err)
	}
	c := prepared.Candidate
	harness := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
	run := func(operation string, options ...string) {
		t.Helper()
		args := []string{"integration", operation, "--project-root", binding.Manifest.ProjectRoot, "--git", grant.ArtifactGitExecutable,
			"--id", c.ID, "--revision", c.Revision, "--confirm"}
		if output, err := exec.CommandContext(ctx, harness, append(args, options...)...).CombinedOutput(); err != nil {
			t.Fatalf("disposable known-answer integration %s: %v\n%s", operation, err, output)
		}
	}
	run("verify", "--pass", "--evidence", "retained-prerequisite-fixture")
	run("promote", "--target", c.TargetRef, "--base", c.TargetRevision, "--confirm-exclusive-git-custody")
	var accepted store.IntegrationAcceptance
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", map[string]string{
		"candidate_id": c.ID, "candidate_revision": c.Revision,
	}, &accepted); err != nil || accepted.LeftEvidence == "" || accepted.Revision != c.Revision {
		t.Fatalf("accept known-answer consumer output: %+v, %v", accepted, err)
	}
}

func checkCoordinatorAcceptedOpenEndedFiles(t *testing.T, ctx context.Context, control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, accepted store.IntegrationAcceptance) {
	t.Helper()
	manifest, err := capture.OpenEndedMeasurement()
	if err != nil {
		t.Fatal(err)
	}
	const read = "coordinator_read_committed_artifact"
	args := map[string]string{"task_id": capture.TaskID, "evidence_id": accepted.LeftEvidence}
	var result store.AcceptedCommittedArtifact
	if err := callProductiveCoordinator(ctx, control, read, args, &result); err == nil {
		t.Fatal("coordinator open-ended read accepted an omitted file selector")
	}
	args["relative_path"] = "../calculator.go"
	if err := callProductiveCoordinator(ctx, control, read, args, &result); err == nil {
		t.Fatal("coordinator read a path outside the measured files")
	}
	for _, measured := range manifest.Files {
		args["relative_path"] = measured.Path
		err := callProductiveCoordinator(ctx, control, read, args, &result)
		body, decodeErr := base64.StdEncoding.DecodeString(result.Base64)
		if err != nil || decodeErr != nil || result.TaskID != capture.TaskID || result.EvidenceID != accepted.LeftEvidence ||
			result.Revision != accepted.Revision || result.Path != measured.Path || result.SHA256 != measured.SHA256 ||
			int64(len(body)) != measured.Size || fmt.Sprintf("%x", sha256.Sum256(body)) != measured.SHA256 {
			t.Fatalf("coordinator lost the exact accepted file %q after cleanup: %+v, %v", measured.Path, result, err)
		}
	}
	args["evidence_id"] = core.NewID()
	if err := callProductiveCoordinator(ctx, control, read, args, &result); err == nil {
		t.Fatal("coordinator read the measured file without its accepted evidence")
	}
	t.Logf("Coordinator read all %d original measured files from accepted evidence.", len(manifest.Files))
}
