//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

const openEndedFixtureTarget = "refs/heads/agent-harness/open-ended-fixture"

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
	const script = "$ErrorActionPreference='Stop'; $dir=$env:AGENT_HARNESS_CHECK_SNAPSHOT; $source=[IO.File]::ReadAllText([IO.Path]::Combine($dir,'calculator.go')); if ($source.Contains('return a + b') -and [IO.File]::Exists([IO.Path]::Combine($dir,'calculator_test.go')) -and [IO.File]::Exists([IO.Path]::Combine($dir,'totals.go')) -and [IO.File]::Exists([IO.Path]::Combine($dir,'calculator-usage.md'))) { exit 0 }; exit 7"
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
	checkOpenEndedBatchFiles(t, ctx, func(path string) ([]byte, error) {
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
	checkOpenEndedFixtureSuccessor(t, ctx, binding, db, grant, control, capture, predecessorReview, c, validatorTask)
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

	if replay, err := accept(); err != nil || replay != firstAcceptance {
		t.Fatalf("integration replay after cleanup and completion changed evidence: %+v, %v", replay, err)
	}

	t.Log("Anonymous writer and reviewer fixture reached protected combined promotion, integration acceptance and exact replay after target drift required fresh verification.")
}

func checkOpenEndedFixtureSuccessor(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, capture store.WorkspaceArtifactCapture,
	predecessorReview captureReviewRun, integrated store.IntegrationCandidate, validatorTask string,
) {
	t.Helper()
	retireDeliveryReviewer(t, ctx, control, predecessorReview)
	writer := retireDeliveryWriter(t, ctx, db, grant, control, capture)
	review := launchDeliveryValidator(t, ctx, control, capture, integrated, validatorTask, predecessorReview.Assignment.SessionID, writer)
	snapshot, assignment := review.Workspace, review.Assignment
	checkOpenEndedBatchFixture(t, ctx, snapshot.Directory)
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
	completeDeliveryMission(t, ctx, control)
	t.Log("A fresh software v2 validator read the exact combined revision after source cleanup, then settled, retired, and completed the disposable mission.")
}
func retireDeliveryReviewer(t *testing.T, ctx context.Context, control *productiveTaskObserver, review captureReviewRun) {
	t.Helper()
	var retired WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{
		"reservation_id": review.ReservationID,
	}, &retired); err != nil || retired.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("retire exact reviewer: %+v, %v", retired, err)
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
		t.Fatalf("retire and clean the exact integrated writer: %+v, %v", retired, err)
	}
	if _, err := os.Lstat(sourceWorkspace.Directory); !os.IsNotExist(err) {
		t.Fatalf("retired writer directory must be absent: %v", err)
	}
	return writer.NativeSessionID
}

func launchDeliveryValidator(t *testing.T, ctx context.Context, control *productiveTaskObserver,
	capture store.WorkspaceArtifactCapture, integrated store.IntegrationCandidate, validatorTask, previousReviewer, previousWriter string,
) captureReviewRun {
	t.Helper()
	var next struct {
		Work store.FreshWork `json:"fresh_work"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &next); err != nil ||
		len(next.Work.Tasks) != 1 || next.Work.Tasks[0].TaskID != validatorTask || next.Work.Tasks[0].SourceWorkspaceID != capture.WorkspaceID ||
		next.Work.Tasks[0].BaseRevision != integrated.Revision {
		t.Fatalf("expected the software v2 validator to select the retained combined revision: %+v, %v", next.Work, err)
	}
	var snapshot store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", map[string]string{
		"request_id": "delivery-validator-snapshot", "source_workspace_id": capture.WorkspaceID, "review_task_id": validatorTask,
	}, &snapshot); err != nil || snapshot.State != "READY" || snapshot.BaseRevision != integrated.Revision {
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

func fixtureObjective(mode string) string {
	if mode == freshOpenEndedIntegration {
		return "Provide Add for two signed integers and Sum for a batch. Empty batches return zero. Use separate source files, test negative and empty inputs, and document the usage example."
	}
	return "Exercise task-first execution on a disposable runtime."
}

func openEndedFixtureCheckFlags() []string {
	flags := []string{"--passed-git-check", "integer-sum"}
	if os.Getenv(freshWriterProbe) == freshOpenEndedIntegration {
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

func checkOpenEndedBatchFixture(t *testing.T, ctx context.Context, dir string) {
	t.Helper()
	checkOpenEndedBatchFiles(t, ctx, func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(dir, path))
	})
}

func checkOpenEndedBatchFiles(t *testing.T, ctx context.Context, read func(string) ([]byte, error)) {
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
	const tests = "package calculator\nimport \"testing\"\nfunc TestBehavior(t *testing.T) { if Add(13,-6) != 7 || Sum(nil) != 0 || Sum([]int{-4,7,-1}) != 2 || Sum([]int{-5, -3}) != -8 { t.Fatal(\"incorrect batch behavior\") } }\n"
	if err := os.WriteFile(filepath.Join(dir, "independent_test.go"), []byte(tests), 0600); err != nil {
		t.Fatal(err)
	}
	check := exec.CommandContext(ctx, "go", "test", "calculator.go", "totals.go", "independent_test.go")
	check.Dir = dir
	check.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("independent batch behavior: %v\n%s", err, output)
	}
}
