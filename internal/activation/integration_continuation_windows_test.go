package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

const (
	mixedPeerPath       = "integration-peer.txt"
	mixedPeerBytes      = "Independent integration fixture.\n"
	mixedSuccessorPath  = "successor.txt"
	mixedSuccessorBytes = "Fresh integration successor fixture.\n"
)

func admitMixedIntegrationSuccessor(t *testing.T, ctx context.Context, control *productiveTaskObserver, prerequisites []string, scopeJSON string) store.TeamInstance {
	t.Helper()
	var definition store.TeamDefinition
	profiles := map[string]store.AgentDefinitionRef{
		"implement": {Name: "implementation-engineer", Version: 1},
		"validate":  {Name: "code-reviewer", Version: 1},
	}
	artifact := store.TeamStageArtifact{Path: mixedSuccessorPath, ExpectedSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(mixedSuccessorBytes)))}
	if scopeJSON != "" {
		scope, err := store.ParseOpenEndedGitScope(scopeJSON)
		if err != nil {
			t.Fatal(err)
		}
		scope.Paths = []store.OpenEndedGitPath{{Path: mixedGuidePath, Mode: "100644"}}
		scope.MaxFiles = 1
		scope.Checks = []store.OpenEndedGitCheck{{ID: "guide-example", Requirement: "Explain signed addition and show that adding 13 and -6 yields 7."}}
		artifact = store.TeamStageArtifact{OpenEnded: &scope}
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_team_publish_reference", map[string]any{
		"name": "integration-successor", "expected_version": 0, "reference": "software-development", "reference_version": 2,
		"agents_by_stage": profiles, "artifact": artifact,
	}, &definition); err != nil || len(definition.Stages) != 2 || definition.Stages[0].FreshWorkspace != "GIT_WORKTREE" ||
		definition.Stages[1].FreshWorkspace != "READ_ONLY_SNAPSHOT" {
		t.Fatalf("could not publish the fresh development reference: %+v, %v", definition, err)
	}
	var team store.TeamInstance
	if err := callProductiveCoordinator(ctx, control, "coordinator_team_instantiate", map[string]any{
		"request_id": "mixed-integration-consumer", "name": definition.Name, "definition_name": definition.Name,
		"definition_version": definition.Version, "objective": "Consume both integrated fixture outputs",
		"prerequisites": prerequisites,
	}, &team); err != nil || len(team.Stages) != 2 || team.Stages[0].State != core.Pending {
		t.Fatalf("integration dependent did not wait for pending peer: %+v, %v", team, err)
	}
	return team
}

func checkMixedRepairIntegration(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver,
	root string, revised store.WorkspaceArtifactCapture, closed store.CaptureRepairCloseout, args map[string]any, team store.TeamInstance,
	preparedSuccessorID string, repairedReview store.NativeReviewArtifact,
) {
	t.Helper()
	const path, contents = mixedPeerPath, mixedPeerBytes
	const successorPath, successorBytes = mixedSuccessorPath, mixedSuccessorBytes
	successorDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(successorBytes)))
	delivered := captureMixedFixtureInput(t, ctx, db, grant, control, args, path, contents, revised.ScopeJSON != "")
	workspace, peer := delivered.workspace, delivered.capture
	if revised.ScopeJSON != "" {
		checkMixedOpenEndedIntegration(t, ctx, db, grant, control, root, repairedReview, revised, closed, peer, delivered.assignment.SessionID, team)
		return
	}
	dependent := team.Stages[0]
	run := func(exe string, arguments ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, exe, arguments...).CombinedOutput(); err != nil {
			t.Fatalf("disposable command %s: %s, %v", arguments[0], output, err)
		}
	}
	git, harness, base := grant.ArtifactGitExecutable, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), workspace.BaseRevision
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, base)
	var prepared struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": "prepare-mixed-repair", "left_workspace_id": peer.WorkspaceID, "right_workspace_id": revised.WorkspaceID, "target_revision": base,
	}, &prepared); err != nil || prepared.Candidate.State != "READY" {
		t.Fatalf("mixed integration preparation failed: %+v, %v", prepared, err)
	}
	candidate := prepared.Candidate
	run(harness, "integration", "verify", "--project-root", root, "--git", git, "--id", candidate.ID, "--revision", candidate.Revision,
		"--evidence", "fixture-combined-artifact-check", "--pass", "--confirm")
	run(harness, "integration", "promote", "--project-root", root, "--git", git, "--id", candidate.ID, "--revision", candidate.Revision,
		"--target", grant.IntegrationTarget, "--base", base, "--confirm-exclusive-git-custody", "--confirm")
	const operation = "coordinator_integration_accept_and_continue"
	request := map[string]string{"candidate_id": candidate.ID, "candidate_revision": candidate.Revision}
	var result struct {
		Acceptance store.IntegrationAcceptance
		Request    string `json:"continuation_request_id"`
	}
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, base, candidate.Revision)
	if err := callProductiveCoordinator(ctx, control, operation, request, &result); err == nil {
		t.Fatal("moved target did not fence mixed integration acceptance")
	}
	if state, err := db.StatusForProject(peer.TaskID, grant.ProjectID); err != nil || state["state"] != core.Verifying {
		t.Fatalf("target drift lost the pending peer handoff: %+v, %v", state, err)
	}
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, candidate.Revision, base)
	binding, err := BindCoordinator(root)
	if err != nil {
		t.Fatal(err)
	}
	fixtureDB, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixtureDB.Close()
	if _, err := fixtureDB.Exec(`UPDATE capture_repair_closeouts SET response=json_set(response,'$.revision',?) WHERE task_id=?`,
		candidate.Revision, revised.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, operation, request, &result); err == nil {
		t.Fatal("integration substituted the combined revision for protected repair evidence")
	}
	if state, err := db.StatusForProject(peer.TaskID, grant.ProjectID); err != nil || state["state"] != core.Verifying || state["acceptance"] != nil {
		t.Fatalf("invalid repair evidence did not roll back peer acceptance: %+v, %v", state, err)
	}
	if _, err := fixtureDB.Exec(`UPDATE capture_repair_closeouts SET response=? WHERE task_id=?`, store.Marshal(closed), revised.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, operation, request, &result); err != nil ||
		result.Acceptance.RightEvidence != closed.EvidenceID || result.Acceptance.LeftEvidence == "" ||
		result.Acceptance.ContinuationEvidence() != result.Acceptance.LeftEvidence ||
		result.Request != store.ArtifactCapacityRequestID(result.Acceptance.LeftEvidence) {
		t.Fatalf("mixed integration lost the original repair or peer continuation evidence: %+v, %v", result, err)
	}
	if capacity, status, err := db.CoordinatorIntegrationContinuation(grant, candidate.ID, candidate.Revision); err != nil || capacity != grant.MaxConcurrency || status != "" {
		t.Fatalf("mixed integration did not reserve capacity on its newly accepted peer: %d %s, %v", capacity, status, err)
	}
	var replay store.IntegrationAcceptance
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", request, &replay); err != nil || replay != result.Acceptance {
		t.Fatalf("mixed integration replay changed evidence: %+v, %v", replay, err)
	}
	state, err := db.StatusForProject(dependent.TaskID, grant.ProjectID)
	if err != nil || state["state"] != core.Ready {
		t.Fatalf("mixed integration did not release the downstream task: %+v, %v", state, err)
	}
	if ready, err := db.ReadyDelegatedNativeTasks(grant, dependent.TaskID, 1); err != nil || len(ready) != 0 {
		t.Fatalf("legacy continuation considered the fresh Git stage: %+v, %v", ready, err)
	}
	var repair struct {
		Acceptance struct {
			Revision   string
			EvidenceID string `json:"evidence_id"`
		}
	}
	if err := callProductiveCoordinator(ctx, control, "task_get", map[string]string{"project_id": grant.ProjectID, "task_id": revised.TaskID}, &repair); err != nil ||
		repair.Acceptance.Revision != revised.Revision || repair.Acceptance.EvidenceID != closed.EvidenceID {
		t.Fatalf("combined acceptance overwrote the repair's reviewed revision: %+v, %v", repair, err)
	}
	t.Logf("mixed candidate %s at %s retained repair evidence %s on %s and accepted peer under %s, releasing dependent %s",
		candidate.ID, candidate.Revision, closed.EvidenceID, revised.Revision, result.Acceptance.LeftEvidence, dependent.TaskID)
	var view struct {
		Work store.FreshWork `json:"fresh_work"`
	}

	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Work.State != "READY" || len(view.Work.Tasks) == 0 || view.Work.Tasks[0].TaskID != dependent.TaskID ||
		view.Work.Tasks[0].Profile != (store.AgentDefinitionRef{Name: "implementation-engineer", Version: 1}) || view.Work.Tasks[0].WorkspaceStrategy != "GIT_WORKTREE" ||
		view.Work.Tasks[0].PreparedWorkspaceID != preparedSuccessorID {
		t.Fatalf("integration did not surface its fresh successor: %+v, %v", view.Work, err)
	}
	pick := view.Work.Tasks[0]
	successorWorkspace, err := db.Workspace(grant.ProjectID, pick.PreparedWorkspaceID)
	if err != nil || successorWorkspace.State != "READY" || successorWorkspace.BaseRevision != pick.BaseRevision {
		t.Fatalf("suggested successor workspace lost its readiness or base: %+v, %v", successorWorkspace, err)
	}
	launchArgs := map[string]any{"task_id": pick.TaskID, "expected_version": pick.ExpectedVersion,
		"workspace_id": pick.PreparedWorkspaceID, "request_id": "launch-fresh-integration-successor"}
	var successor, launchReplay struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", launchArgs, &successor); err != nil ||
		successor.Reservation.State != store.NativeWorkerObserved || successor.Turn == "" || successor.Reservation.NativeSessionID == delivered.assignment.SessionID {
		t.Fatalf("could not continue with a distinct fresh writer: %+v, %v", successor, err)
	}
	t.Logf("fresh successor turn %s reused unbound worktree %s prepared before coordinator replacement", successor.Turn, preparedSuccessorID)
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", launchArgs, &launchReplay); err != nil ||
		launchReplay.Reservation.ID != successor.Reservation.ID || launchReplay.Turn != successor.Turn {
		t.Fatalf("fresh successor changed on replay: %+v, %v", launchReplay, err)
	}
	successorAssignment := core.Assignment{ID: successor.Delivery["assignment_id"], TaskID: pick.TaskID,
		SessionID: successor.Reservation.NativeSessionID, Generation: successor.Generation}
	status, err := db.DirectiveStatusForWorker(grant.ProjectID, successorAssignment, successor.Delivery["outbox_id"])
	pinned, ok := status["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || pinned.Execution == nil || pinned.Execution.Workflow != team.DefinitionName ||
		pinned.Execution.WorkflowVersion != team.DefinitionVersion || len(pinned.Prerequisites) != 3 {
		t.Fatalf("fresh successor lost the workflow or accepted inputs: %+v, %v", status, err)
	}
	for _, input := range pinned.Prerequisites {
		if input.TaskID == repairedReview.TaskID {
			if input.State != core.Accepted || input.Review == nil || input.Review.ID != repairedReview.EvidenceID ||
				input.Review.SHA256 != repairedReview.SHA256 {
				t.Fatalf("fresh successor lost the rebound accepted review: %+v", input)
			}
			continue
		}
		revision, evidence, expected := "", "", ""
		switch input.TaskID {
		case revised.TaskID:
			revision, evidence, expected = revised.Revision, closed.EvidenceID, revised.SHA256
		case peer.TaskID:
			revision, evidence, expected = candidate.Revision, result.Acceptance.LeftEvidence, peer.SHA256
		}
		if revision == "" || input.State != core.Accepted || input.Acceptance == nil ||
			input.Acceptance.Revision != revision || input.Acceptance.EvidenceID != evidence ||
			input.Artifact == nil || input.Artifact.ExpectedSHA256 != expected {
			t.Fatalf("fresh successor lost exact accepted prerequisite: %+v", input)
		}
	}
	if _, err := os.Lstat(filepath.Join(successorWorkspace.Directory, path)); !os.IsNotExist(err) {
		t.Fatalf("fixture successor checkout should lack the integrated peer file: %v", err)
	}
	worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.conn.CloseNow() })
	worker.threadID = successorAssignment.SessionID
	receipt := map[string]string{"project_id": grant.ProjectID, "task_id": successorAssignment.TaskID,
		"assignment_id": successorAssignment.ID, "session_id": successorAssignment.SessionID,
		"generation": fmt.Sprint(successorAssignment.Generation), "outbox_id": successor.Delivery["outbox_id"]}
	const inputKey = "prerequisite_git_evidence_id"
	const readTool = "task_delivery_status"
	receipt[inputKey] = core.NewID()
	var shared store.CommittedPrerequisite
	if err := callProductiveMCP(ctx, worker, "agent_harness", readTool, receipt, &shared); err == nil {
		t.Fatal("worker read evidence outside its delivered prerequisites")
	}
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, base, candidate.Revision)
	for _, input := range pinned.Prerequisites {
		if input.TaskID == repairedReview.TaskID {
			continue
		}
		receipt[inputKey] = input.Acceptance.EvidenceID
		err := callProductiveMCP(ctx, worker, "agent_harness", readTool, receipt, &shared)
		body, decodeErr := base64.StdEncoding.DecodeString(shared.Base64)
		if err != nil || decodeErr != nil || shared.EvidenceID != input.Acceptance.EvidenceID || shared.TaskID != input.TaskID ||
			shared.Path != input.Artifact.Path || shared.Revision != input.Acceptance.Revision ||
			shared.SHA256 != input.Artifact.ExpectedSHA256 || fmt.Sprintf("%x", sha256.Sum256(body)) != shared.SHA256 {
			t.Fatalf("worker did not read the exact accepted Git prerequisite %s: %+v, %v", input.TaskID, shared, err)
		}
		if input.TaskID == peer.TaskID && string(body) != contents {
			t.Fatal("worker did not receive the integrated peer bytes")
		}
	}
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, candidate.Revision, base)
	receipt[inputKey] = result.Acceptance.LeftEvidence
	if _, err := fixtureDB.Exec(`UPDATE committed_artifact_verifications SET blob_size=? WHERE evidence_id=?`,
		store.MaxCommittedPrerequisiteBytes+1, result.Acceptance.LeftEvidence); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveMCP(ctx, worker, "agent_harness", readTool, receipt, &shared); err == nil ||
		!strings.Contains(err.Error(), "lacks a current bounded verification") {
		t.Fatalf("worker did not reject oversized prerequisite evidence: %v", err)
	}
	if _, err := fixtureDB.Exec(`UPDATE committed_artifact_verifications SET blob_size=? WHERE evidence_id=?`,
		len(contents), result.Acceptance.LeftEvidence); err != nil {
		t.Fatal(err)
	}
	receipt["outbox_id"] = delivered.outbox
	if err := callProductiveMCP(ctx, worker, "agent_harness", readTool, receipt, &shared); err == nil {
		t.Fatal("worker read its prerequisite using another assignment's outbox")
	}
	t.Logf("fresh writer turn %s read both accepted Git prerequisite blobs through its exact delivery while the integration target differed",
		successor.Turn)
	t.Logf("integration released fresh-only dependent %s with both exact accepted inputs and one native successor turn %s",
		pick.TaskID, successor.Turn)
	stopCaptureFixtureTurn(t, ctx, grant, control, successorWorkspace, successor.Reservation.ID,
		successorAssignment.SessionID, successor.Turn, "coordinator_interrupt_writer")
	if err := os.WriteFile(filepath.Join(successorWorkspace.Directory, successorPath), []byte(successorBytes), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: successorAssignment,
		OutboxID: successor.Delivery["outbox_id"], QueueID: successor.Turn, Payload: "Fixture successor file after native interruption",
		Kind: store.CommittedArtifactGate, Outcome: "UNKNOWN", Digest: "sha256:" + successorDigest}); err != nil {
		t.Fatal(err)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, successorAssignment.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var successorCapture store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": successorWorkspace.ID, "task_id": successorAssignment.TaskID, "expected_version": target.Version,
	}, &successorCapture); err != nil || successorCapture.State != "PRESERVED" {
		t.Fatalf("could not capture the fresh successor artifact: %+v, %v", successorCapture, err)
	}
	var nextIntegration struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": "prepare-reference-successor-integration", "left_workspace_id": successorCapture.WorkspaceID, "target_revision": candidate.Revision,
	}, &nextIntegration); err != nil || nextIntegration.Candidate.State != "READY" ||
		nextIntegration.Candidate.Revision == successorCapture.Revision {
		t.Fatalf("successor did not produce a distinct combined revision: %+v, %v", nextIntegration, err)
	}
	combined := nextIntegration.Candidate
	run(harness, "integration", "verify", "--project-root", root, "--git", git, "--id", combined.ID, "--revision", combined.Revision,
		"--evidence", "fixture-successor-combined-artifact-check", "--pass", "--confirm")
	run(harness, "integration", "promote", "--project-root", root, "--git", git, "--id", combined.ID, "--revision", combined.Revision,
		"--target", grant.IntegrationTarget, "--base", candidate.Revision, "--confirm-exclusive-git-custody", "--confirm")
	var snapshot store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", map[string]string{
		"request_id": "prepare-reference-validator", "source_workspace_id": successorCapture.WorkspaceID, "review_task_id": team.Stages[1].TaskID,
	}, &snapshot); err == nil || !strings.Contains(err.Error(), "requires its exact accepted artifact revision") {
		t.Fatalf("validator prepared a snapshot before predecessor acceptance: %+v, %v", snapshot, err)
	}
	var successorAccepted store.IntegrationAcceptance
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", map[string]string{
		"candidate_id": combined.ID, "candidate_revision": combined.Revision,
	}, &successorAccepted); err != nil || successorAccepted.Revision != combined.Revision || successorAccepted.LeftEvidence == "" {
		t.Fatalf("could not accept the combined successor: %+v, %v", successorAccepted, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Work.State != "READY" || len(view.Work.Tasks) == 0 || view.Work.Tasks[0].TaskID != team.Stages[1].TaskID ||
		view.Work.Tasks[0].BaseRevision != combined.Revision || view.Work.Tasks[0].SourceWorkspaceID != successorCapture.WorkspaceID {
		t.Fatalf("validator planner lost the accepted implementation revision: %+v, %v", view.Work, err)
	}
	validator := view.Work.Tasks[0]
	snapshotArgs := map[string]string{"request_id": "prepare-reference-validator", "source_workspace_id": peer.WorkspaceID, "review_task_id": validator.TaskID}
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err == nil ||
		!strings.Contains(err.Error(), "capture snapshot must match the accepted artifact revision") {
		t.Fatalf("validator did not reject a different preserved revision: %+v, %v", snapshot, err)
	}
	snapshotArgs["source_workspace_id"] = validator.SourceWorkspaceID
	run(git, "-C", root, "update-ref", combined.Ref(), successorCapture.Revision, combined.Revision)
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err == nil ||
		!strings.Contains(err.Error(), "requires the exact accepted integration ref") {
		t.Fatalf("validator accepted an integration ref that moved: %+v, %v", snapshot, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
		len(view.Work.Tasks) == 0 || view.Work.Tasks[0].CaptureSnapshot == nil ||
		view.Work.Tasks[0].CaptureSnapshot.PrepareRequestID != snapshotArgs["request_id"] ||
		view.Work.Tasks[0].CaptureSnapshot.State != "RESERVED" {
		t.Fatalf("could not recover the reserved snapshot request: %+v, %v", view.Work, err)
	}
	reservedSnapshot := view.Work.Tasks[0].CaptureSnapshot.WorkspaceID
	run(git, "-C", root, "update-ref", combined.Ref(), combined.Revision, successorCapture.Revision)
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err != nil ||
		snapshot.State != "READY" || snapshot.BaseRevision != combined.Revision || snapshot.ID != reservedSnapshot {
		t.Fatalf("could not prepare the accepted implementation snapshot: %+v, %v", snapshot, err)
	}
	checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, successorPath), successorBytes)
	checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, path), contents)
	var validation struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", map[string]any{
		"request_id": "launch-reference-validator", "workspace_id": snapshot.ID, "task_id": validator.TaskID,
		"expected_version": validator.ExpectedVersion,
	}, &validation); err != nil || validation.Turn == "" {
		t.Fatalf("could not start fresh validation of the accepted revision: %+v, %v", validation, err)
	}
	t.Logf("development reference started validator turn %s on combined revision %s from capture %s and replayed snapshot %s",
		validation.Turn, combined.Revision, successorCapture.Revision, snapshot.ID)
	validationAssignment := core.Assignment{ID: validation.Delivery["assignment_id"], TaskID: validator.TaskID,
		SessionID: validation.Reservation.NativeSessionID, Generation: validation.Generation}
	claim, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: validationAssignment, OutboxID: validation.Delivery["outbox_id"], QueueID: validation.Turn,
		Payload: "Fixture handoff for the combined revision", Kind: store.IndependentReviewGate, Outcome: "PASS",
		ReviewText: "The exact combined snapshot contains the successor and independent peer fixtures.",
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CoordinatorNativeReviewArtifact(grant, validator.TaskID, claim["review_artifact_id"])
	if err != nil || report.SnapshotRevision != combined.Revision || report.SnapshotCapture == nil ||
		report.SnapshotCapture.SourceWorkspaceID != successorCapture.WorkspaceID {
		t.Fatalf("validator report lost the combined revision or source capture: %+v, %v", report, err)
	}
	stopCaptureFixtureTurn(t, ctx, grant, control, snapshot, validation.Reservation.ID, validationAssignment.SessionID,
		validation.Turn, "coordinator_interrupt_reviewer")
	var settled map[string]string
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_capture_review", map[string]string{
		"reservation_id": validation.Reservation.ID, "evidence_id": report.EvidenceID,
	}, &settled); err != nil || settled["settled_turn_id"] != validation.Turn {
		t.Fatalf("could not settle the exact combined review turn: %+v, %v", settled, err)
	}
	fixtureAttester := core.NewID()
	if err := db.EnrollSessionForProjectRole(fixtureAttester, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	run(harness, "task", "approve-review", "--project-root", root, "--git", git, "--task", report.TaskID,
		"--expected-version", fmt.Sprint(report.Version), "--reviewer", fixtureAttester, "--revision", combined.Revision,
		"--evidence", report.EvidenceID, "--review-sha256", report.SHA256, "--submitted-artifact",
		"--explanation", "Disposable attestation of the combined snapshot fixture", "--confirm")
	type completionView struct {
		Version  int                   `json:"mission_version"`
		Progress store.MissionProgress `json:"mission_progress"`
	}
	readCompletion := func() completionView {
		t.Helper()
		var view completionView
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	blocked := readCompletion()
	if blocked.Progress.CompletionState != "BLOCKED" || blocked.Progress.CompletionBlockers["unarchived_snapshot_reviewers"] != 1 {
		t.Fatalf("software closeout did not surface the final reviewer before archive: %+v", blocked)
	}
	var premature map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_mission_complete", map[string]int{"expected_version": blocked.Version}, &premature); err != nil ||
		premature["completion_state"] != "BLOCKED" || premature["mission_version"] != float64(blocked.Version) {
		t.Fatalf("closeout advanced while the final reviewer still required archive: %+v, %v", premature, err)
	}
	var archived WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{
		"reservation_id": validation.Reservation.ID,
	}, &archived); err != nil || archived.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("could not archive the combined reviewer: %+v, %v", archived, err)
	}
	cleanup := map[string]any{"workspace_id": snapshot.ID, "expected_version": snapshot.Version}
	var removed struct{ State string }
	run(git, "-C", root, "update-ref", successorCapture.Ref, combined.Revision, successorCapture.Revision)
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", cleanup, &removed); err == nil {
		t.Fatal("cleanup accepted drift in the preserved source capture")
	}
	checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, successorPath), successorBytes)
	run(git, "-C", root, "update-ref", successorCapture.Ref, successorCapture.Revision, combined.Revision)
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", cleanup, &removed); err != nil || removed.State != "REMOVED" {
		t.Fatalf("could not clean up the archived combined snapshot: %+v, %v", removed, err)
	}
	blocked = readCompletion()
	if blocked.Progress.CompletionState != "BLOCKED" || blocked.Progress.CompletionBlockers["unarchived_fresh_writers"] != 2 ||
		blocked.Progress.CompletionBlockers["unarchived_snapshot_reviewers"] != 0 {
		t.Fatalf("software closeout lost its two writer archive obligations: %+v", blocked)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_mission_complete", map[string]int{"expected_version": blocked.Version}, &premature); err != nil ||
		premature["completion_state"] != "BLOCKED" || premature["mission_version"] != float64(blocked.Version) {
		t.Fatalf("closeout advanced before fresh writers had recorded retirement: %+v, %v", premature, err)
	}

	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil || inventory.Truncated {
		t.Fatalf("could not discover accepted writer archive obligations: %+v, %v", inventory, err)
	}
	obligations := make(map[string]NativeAssignmentStatus, len(inventory.Assignments))
	for _, item := range inventory.Assignments {
		if item.ArchiveRequired && item.Role == core.RoleImplementation {
			obligations[item.WorkspaceID] = item
		}
	}
	if len(obligations) != 2 {
		t.Fatalf("expected exactly two accepted writers awaiting archive: %+v", inventory)
	}
	for index, writer := range []struct {
		reservation, turn string
		workspace         store.Workspace
		capture           store.WorkspaceArtifactCapture
		integration       store.IntegrationCandidate
		accepted          store.IntegrationAcceptance
	}{
		{delivered.reservation, delivered.turn, workspace, peer, candidate, result.Acceptance},
		{successor.Reservation.ID, successor.Turn, successorWorkspace, successorCapture, combined, successorAccepted},
	} {
		item := obligations[writer.workspace.ID]
		if item.ReservationID != writer.reservation || item.StartedTurnID != writer.turn || item.SettledTurnID != writer.turn ||
			item.TaskState != core.Accepted || item.AssignmentState != "RELEASED" || item.ExecutionSlot != "RELEASED" {
			t.Fatalf("archive inventory did not identify the exact accepted writer: %+v", item)
		}
		args := map[string]any{"reservation_id": item.ReservationID, "cleanup_workspace": true}
		for _, execution := range []string{"OBSERVED_ARCHIVED", "ARCHIVE_RECORDED"} {
			var retired struct {
				WorkerStatus
				Cleanup struct {
					State    string
					Attempts int `json:"cleanup_attempts"`
				} `json:"workspace_cleanup"`
			}
			if err := callProductiveCoordinator(ctx, control, "coordinator_retire_completed_managed_writer", args, &retired); err != nil ||
				retired.Provision.ID != writer.reservation || retired.Provision.WorkspaceID != writer.workspace.ID ||
				retired.Execution != execution || retired.Cleanup.State != "REMOVED" || retired.Cleanup.Attempts != 1 {
				t.Fatalf("integrated writer %s did not retire and clean up once: %+v, %v", writer.turn, retired, err)
			}
			if execution == "OBSERVED_ARCHIVED" && (retired.Observation == nil || retired.Observation.Turn == nil || retired.Observation.Turn.ID != writer.turn) {
				t.Fatalf("integrated writer archive did not observe the original turn %s: %+v", writer.turn, retired.Observation)
			}
		}
		if _, err := os.Lstat(writer.workspace.Directory); !os.IsNotExist(err) {
			t.Fatalf("integrated writer worktree still exists: %v", err)
		}
		for _, retained := range []struct{ ref, revision string }{
			{writer.capture.Ref, writer.capture.Revision}, {writer.integration.Ref(), writer.accepted.Revision},
		} {
			revision, err := exec.CommandContext(ctx, git, "-C", root, "rev-parse", "--verify", retained.ref+"^{commit}").Output()
			if err != nil || strings.TrimSpace(string(revision)) != retained.revision {
				t.Fatalf("writer retirement lost retained Git ref %s: %s, %v", retained.ref, revision, err)
			}
			body, err := exec.CommandContext(ctx, git, "-C", root, "cat-file", "blob", retained.revision+":"+writer.capture.Path).Output()
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(body)) != writer.capture.SHA256 {
				t.Fatalf("writer retirement lost %s on Git revision %s: %v", writer.capture.Path, retained.revision, err)
			}
		}
		var replay store.IntegrationAcceptance
		if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", map[string]string{
			"candidate_id": writer.accepted.CandidateID, "candidate_revision": writer.accepted.Revision,
		}, &replay); err != nil || replay != writer.accepted {
			t.Fatalf("writer retirement lost the original integration acceptance: %+v, %v", replay, err)
		}
		t.Logf("archived integrated writer turn %s, removed worktree %s once and retained capture %s and acceptance %s",
			writer.turn, writer.workspace.ID, writer.capture.Revision, writer.accepted.LeftEvidence)
		if remaining := readCompletion().Progress.CompletionBlockers["unarchived_fresh_writers"]; remaining != 1-index {
			t.Fatalf("unexpected writer archive count after retiring %s: %d", item.ReservationID, remaining)
		}
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil ||
		inventory.Truncated || len(inventory.Assignments) != 0 {
		t.Fatalf("retired integrated writers still occupied native inventory: %+v, %v", inventory, err)
	}
	retained, err := db.CoordinatorNativeReviewArtifact(grant, validator.TaskID, report.EvidenceID)
	if err != nil || retained.AttestedRevision != combined.Revision || retained.Text != report.Text {
		t.Fatalf("integrated workspace cleanup lost the retained review: %+v, %v", retained, err)
	}
	t.Logf("combined validator retained attested report %s after removal of snapshot %s and both integrated worktrees", report.EvidenceID, snapshot.ID)
	ready := readCompletion()
	if ready.Progress.CompletionState != "READY" || ready.Progress.TaskStates[core.Accepted] != 5 ||
		ready.Progress.TaskStates[core.Superseded] != 2 || ready.Progress.BlockingFindingCount != 0 {
		t.Fatalf("software mission did not settle all seven tasks: %+v", ready)
	}
	complete := func() map[string]any {
		t.Helper()
		var result map[string]any
		if err := callProductiveCoordinator(ctx, control, "coordinator_mission_complete", map[string]int{"expected_version": ready.Version}, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	completed := complete()
	if completed["mission_state"] != core.MissionCompleted || completed["completion_state"] != "COMPLETED" ||
		completed["mission_id"] != grant.MissionID || completed["mission_version"] != float64(ready.Version+1) {
		t.Fatalf("coordinator could not complete the software mission: %+v", completed)
	}
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	if replay := complete(); replay["mission_version"] != completed["mission_version"] || replay["completion_state"] != "COMPLETED" {
		t.Fatalf("replacement connection lost the exact mission disposition: %+v", replay)
	}
	if final := readCompletion(); final.Progress.CompletionState != "COMPLETED" || final.Progress.TaskStates[core.Accepted] != 5 ||
		final.Progress.TaskStates[core.Superseded] != 2 || final.Progress.NativeExecution != (store.MissionNativeExecution{
		ProvisionAttempts: 7, FreshProvisionAttempts: 7, FreshStartIntents: 7, FreshStartReceipts: 7,
	}) {
		t.Fatalf("software mission lost its final task outcomes: %+v", final)
	}
	t.Logf("coordinator completed software mission %s at version %v with five accepted and two superseded tasks", grant.MissionID, completed["mission_version"])
	const readArtifact = "coordinator_read_committed_artifact"
	var capability struct {
		ReadDelegated bool `json:"committed_artifact_read_delegated"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &capability); err != nil || !capability.ReadDelegated {
		t.Fatalf("completed mission did not advertise accepted Git artifact readback: %+v, %v", capability, err)
	}
	for _, input := range []struct {
		capture       store.WorkspaceArtifactCapture
		evidence, rev string
		contents      string
	}{
		{peer, result.Acceptance.LeftEvidence, candidate.Revision, contents},
		{successorCapture, successorAccepted.LeftEvidence, combined.Revision, successorBytes},
	} {
		var artifact store.AcceptedCommittedArtifact
		args := map[string]string{"task_id": input.capture.TaskID, "evidence_id": input.evidence}
		err := callProductiveCoordinator(ctx, control, readArtifact, args, &artifact)
		if err != nil || artifact.TaskID != input.capture.TaskID || artifact.EvidenceID != input.evidence ||
			artifact.Path != input.capture.Path || artifact.Revision != input.rev || artifact.SHA256 != input.capture.SHA256 ||
			artifact.Base64 != base64.StdEncoding.EncodeToString([]byte(input.contents)) {
			t.Fatalf("coordinator lost accepted Git artifact after mission completion: %+v, %v", artifact, err)
		}
		var graph store.TaskNeighborhood
		if err := callProductiveCoordinator(ctx, control, "coordinator_task_neighborhood", map[string]any{
			"task_id": input.capture.TaskID, "direction": "both", "depth": 1,
		}, &graph); err != nil || graph.Truncated || graph.Anchor != "task:"+artifact.TaskID {
			t.Fatalf("invalid graph after cleanup: %+v, %v", graph, err)
		}
		accepted, consumers := false, 0
		inputs := make(map[string]bool)
		for _, edge := range graph.Edges {
			if edge.Relation == "ACCEPTED_WITH" && edge.From == graph.Anchor &&
				edge.To == "evidence:"+artifact.EvidenceID && edge.Revision == artifact.Revision {
				accepted = true
			}
			if edge.Relation == "DEPENDS_ON" && edge.From == graph.Anchor {
				inputs[edge.To] = true
			}
			if edge.Relation == "DEPENDS_ON" && edge.To == graph.Anchor {
				consumers++
			}
		}
		if !accepted || consumers == 0 || (artifact.Path == successorPath &&
			(len(inputs) != 3 || !inputs["task:"+peer.TaskID] || !inputs["task:"+revised.TaskID] || !inputs["task:"+repairedReview.TaskID])) {
			t.Fatalf("graph and accepted artifact read disagree: %+v, %+v", graph, artifact)
		}
		t.Logf("retained artifact graph task %s matched evidence %s and revision %s, prerequisites=%d consumers=%d",
			artifact.TaskID, artifact.EvidenceID, artifact.Revision, len(inputs), consumers)
	}
	var denied store.AcceptedCommittedArtifact
	if err := callProductiveCoordinator(ctx, control, readArtifact, map[string]string{
		"task_id": peer.TaskID, "evidence_id": successorAccepted.LeftEvidence,
	}, &denied); err == nil {
		t.Fatal("coordinator read another task's accepted Git blob")
	}
	if err := callProductiveCoordinator(ctx, control, readArtifact, map[string]string{
		"task_id": successorCapture.TaskID, "evidence_id": successorAccepted.LeftEvidence, "revision": successorCapture.Revision,
	}, &denied); err == nil {
		t.Fatal("coordinator accepted a caller revision override")
	}
	t.Logf("completed mission returned both retained Git blobs at their exact integration acceptance revisions %s and %s",
		candidate.Revision, combined.Revision)
}

func checkNativeIntegrationContinuation(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, base string) {
	t.Helper()
	files := []string{"integration-left.txt", "integration-right.txt"}
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "single" {
		files = files[:1]
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := binding.Manifest.ProjectRoot
	parent := filepath.Join(filepath.Dir(root), "wt")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(exe string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(ctx, exe, args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("disposable command %s failed: %s, %v", args[0], out, err)
		}
		return out
	}
	inputs := make([]store.Workspace, len(files))
	tasks := make([]string, len(files))
	for i, file := range files {
		out := run(harness, "workspace", "prepare", "--project-root", root, "--workspace-root", parent,
			"--mission", grant.MissionID, "--base", base, "--git", git, "--request-id", "prepare-"+file, "--confirm")
		if err := json.Unmarshal(out, &inputs[i]); err != nil || inputs[i].State != "READY" {
			t.Fatalf("invalid scratch worktree: %s, %v", out, err)
		}
		content := []byte("fixture artifact " + file + "\n")
		digest := fmt.Sprintf("%x", sha256.Sum256(content))
		_, task, err := db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, "Preserve "+file,
			core.RoleImplementation, file, digest, nil)
		if err != nil {
			t.Fatal(err)
		}
		worker := "fixture-" + file
		if err := db.EnrollSessionForProjectRole(worker, grant.ProjectID, core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
		tasks[i] = task.ID
		a, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, worker, grant.ProjectID, task.Version, "claim-"+file)
		if err != nil {
			t.Fatal(err)
		}
		queue := "fixture-queue-" + file
		if err := db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
			t.Fatal(err)
		}
		if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: a, OutboxID: outbox, QueueID: queue,
			Receipt: "sha256:fixture", Payload: "fixture handoff", Kind: "TEST", Outcome: "PASS", Digest: "sha256:" + digest}); err != nil {
			t.Fatal(err)
		}
		target, err := db.CommittedArtifactTarget(grant.ProjectID, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(inputs[i].Directory, file), content, 0600); err != nil {
			t.Fatal(err)
		}
		run(harness, "task", "prepare-artifact", "--project-root", root, "--git", git, "--task", task.ID,
			"--workspace", inputs[i].ID, "--base", base, "--expected-version", fmt.Sprint(target.Version), "--confirm")
	}
	var reviewer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": "integration-successor-reviewer"}, &reviewer); err != nil ||
		reviewer.State != store.NativeWorkerObserved {
		t.Fatalf("successor reviewer provisioning failed: %+v, %v", reviewer, err)
	}
	_, successor, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Inert successor for the integrated artifacts", "TEST", core.RoleReviewer,
		tasks)
	if err != nil {
		t.Fatal(err)
	}
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, base)
	var prepared struct{ Candidate store.IntegrationCandidate }
	prepare := map[string]any{"request_id": "prepare-integration", "left_workspace_id": inputs[0].ID, "target_revision": base}
	if len(inputs) == 2 {
		prepare["right_workspace_id"] = inputs[1].ID
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", prepare, &prepared); err != nil || prepared.Candidate.State != "READY" {
		t.Fatalf("integration preparation failed: %+v, %v", prepared, err)
	}
	c := prepared.Candidate
	run(harness, "integration", "verify", "--project-root", root, "--git", git, "--id", c.ID, "--revision", c.Revision,
		"--evidence", "fixture-independent-combined-check", "--pass", "--confirm")
	run(harness, "integration", "promote", "--project-root", root, "--git", git, "--id", c.ID, "--revision", c.Revision,
		"--target", grant.IntegrationTarget, "--base", base, "--confirm-exclusive-git-custody", "--confirm")
	inject, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	if _, err := inject.Exec(`CREATE TRIGGER fixture_interrupt_integration_capacity BEFORE UPDATE OF results ON mission_dispatch_batches
		WHEN OLD.request_id LIKE 'artifact-capacity-%' AND OLD.results='[]'
		BEGIN SELECT RAISE(ABORT,'fixture interrupts integration capacity bookkeeping'); END`); err != nil {
		t.Fatal(err)
	}
	const operation = "coordinator_integration_accept_and_continue"
	args := map[string]any{"candidate_id": c.ID, "candidate_revision": c.Revision}
	var result struct {
		Acceptance store.IntegrationAcceptance
		Status     string                     `json:"continuation_status"`
		Request    string                     `json:"continuation_request_id"`
		Batch      store.MissionDispatchBatch `json:"capacity_batch"`
	}
	if err := callProductiveCoordinator(ctx, control, operation, args, &result); err != nil || result.Status != "UNCONFIRMED" ||
		result.Acceptance.LeftEvidence == "" || (result.Acceptance.RightEvidence != "") != (len(inputs) == 2) {
		t.Fatalf("interrupted continuation lost atomic integration acceptance: %+v, %v", result, err)
	}
	accepted, request := result.Acceptance, result.Request
	evidence := accepted.ContinuationEvidence()
	if evidence == "" || request != store.ArtifactCapacityRequestID(evidence) {
		t.Fatalf("continuation was not bound to the accepted evidence: %s", request)
	}
	if _, err := inject.Exec(`DROP TRIGGER fixture_interrupt_integration_capacity`); err != nil {
		t.Fatal(err)
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var inventory struct {
		Pending []store.PendingArtifactContinuation `json:"pending_artifact_continuations"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &inventory); err != nil || len(inventory.Pending) != 1 ||
		inventory.Pending[0].IntegrationID != c.ID || inventory.Pending[0].EvidenceID != evidence {
		t.Fatalf("fresh connection lost exact pending integration intent: %+v, %v", inventory, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_verify_and_continue", map[string]any{"task_id": inventory.Pending[0].TaskID,
		"expected_version": inventory.Pending[0].Version, "revision": c.Revision}, nil); err == nil {
		t.Fatal("single-artifact path could enter an integration continuation")
	}
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &result); err != nil || result.Status != "RECORDED" ||
		result.Acceptance != accepted || result.Request != request || len(result.Batch.Results) != 2 {
		t.Fatalf("interruption replay changed acceptance or did not recover the batch: %+v, %v", result, err)
	}
	assignment, outbox, queue := productiveTaskDispatch(t, result.Batch.Results[0], successor.ID, reviewer.NativeSessionID)
	if strings.TrimSpace(queue) == "" || assignment.ID == "" || outbox == "" {
		t.Fatal("successor has no actual native receipt")
	}
	exact := store.Marshal(result)
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &result); err != nil || store.Marshal(result) != exact {
		t.Fatalf("exact replay changed the successor dispatch: %+v, %v", result, err)
	}
	if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
		snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatalf("successor delivery did not retain exactly one live assignment and receipt: %+v, %v", snapshot.NativeDelivery, err)
	}
	installed, err := BindCoordinator(root)
	if err != nil {
		t.Fatal(err)
	}
	current := installed.Manifest
	current.ApprovedSessions = nil
	if err := writeManifest(filepath.Join(current.StateRoot, "manifest.json"), current); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &result); err == nil {
		t.Fatal("durable acceptance bypassed the withdrawn coordinator enrollment")
	}
	if err := writeManifest(filepath.Join(current.StateRoot, "manifest.json"), installed.Manifest); err != nil {
		t.Fatal(err)
	}
	var replacement struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	issued := run(harness, "coordinator", "enable", "--project-root", root, "--mission", grant.MissionID,
		"--expected-version", fmt.Sprint(grant.Version), "--max-concurrency", fmt.Sprint(grant.MaxConcurrency), "--dispatch-codex", grant.CodexExecutable,
		"--worker-socket", grant.NativeSocket, "--writable-worker-profile", grant.WritableCodexProfile, "--workspace-writers",
		"--artifact-git", git, "--integration-target", grant.IntegrationTarget, "--allow-integration-acceptance", "--confirm")
	if err := json.Unmarshal(issued, &replacement); err != nil || replacement.Grant.Version <= grant.Version || replacement.Workspace == "" {
		t.Fatalf("replacement fixture grant failed: %s, %v", issued, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &result); err == nil {
		t.Fatal("displaced grant retained integration continuation")
	}
	result.Status = ""
	result.Batch = store.MissionDispatchBatch{}
	// The disposable App Server's trusted project list was fixed when it
	// started. Check the newly installed workspace's own stdio declaration
	// without expanding native trust or reopening the private runtime.
	command := exec.CommandContext(ctx, harness, "mcp", "--coordinator-root", root, "--grant-version", fmt.Sprint(replacement.Grant.Version))
	command.Dir = replacement.Workspace
	requestJSON, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": operation, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	command.Stdin = strings.NewReader(string(requestJSON) + "\n")
	output, err := command.Output()
	var reply struct {
		Result struct{ Content []struct{ Text string } }
	}
	if err != nil || json.Unmarshal(output, &reply) != nil || len(reply.Result.Content) != 1 ||
		json.Unmarshal([]byte(reply.Result.Content[0].Text), &result) != nil || result.Acceptance != accepted ||
		result.Status != "CONTINUATION_BOUND_TO_PRIOR_GRANT" || len(result.Batch.Results) != 0 {
		t.Fatalf("replacement grant gained continuation authority or lost recorded acceptance: %s, %v", output, err)
	}
	if _, err := inject.Exec(`ALTER TABLE integration_acceptances DROP COLUMN right_repair_evidence;
		ALTER TABLE agent_definitions RENAME COLUMN outputs TO OUTPUTS`); err != nil {
		t.Fatal(err)
	}
	if failed, err := store.Open(binding.Database); err == nil {
		failed.Close()
		t.Fatal("injected subsequent duplicate-column migration unexpectedly succeeded")
	} else if !strings.Contains(err.Error(), "duplicate column name: outputs") {
		t.Fatalf("migration failure did not reach injected step: %v", err)
	}
	var columns int
	if err := inject.QueryRow(`SELECT count(*) FROM pragma_table_info('integration_acceptances') WHERE name='right_repair_evidence'`).Scan(&columns); err != nil || columns != 0 {
		t.Fatalf("failed integration migration left a partial column: %d, %v", columns, err)
	}
	if _, err := inject.Exec(`ALTER TABLE agent_definitions RENAME COLUMN OUTPUTS TO outputs`); err != nil {
		t.Fatal(err)
	}
	migrated, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	if _, replay, err := migrated.CoordinatorIntegrationAcceptance(replacement.Grant, c.ID, c.Revision); err != nil || replay != accepted {
		t.Fatalf("migration changed legacy integration acceptance: %+v, %v", replay, err)
	}
	t.Logf("integration %s with %d input(s) preserved acceptance %s and one successor queue %s across interrupted bookkeeping", c.ID, len(inputs), evidence, queue)
}

type mixedFixtureDelivery struct {
	workspace                 store.Workspace
	capture                   store.WorkspaceArtifactCapture
	assignment                core.Assignment
	reservation, turn, outbox string
}

func captureMixedFixtureInput(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, args map[string]any, path, contents string, openEnded bool,
) mixedFixtureDelivery {
	t.Helper()
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	workspace, err := db.Workspace(grant.ProjectID, args["workspace_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	var launch struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &launch); err != nil ||
		launch.Turn == "" || launch.Reservation.State != store.NativeWorkerObserved {
		t.Fatalf("integration peer did not start a fresh turn: %+v, %v", launch, err)
	}
	assignment := core.Assignment{ID: launch.Delivery["assignment_id"], TaskID: args["task_id"].(string),
		SessionID: launch.Reservation.NativeSessionID, Generation: launch.Generation}
	stopCaptureFixtureTurn(t, ctx, grant, control, workspace, launch.Reservation.ID, assignment.SessionID, launch.Turn, "coordinator_interrupt_writer")
	if err := os.WriteFile(filepath.Join(workspace.Directory, path), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if openEnded {
		submitOpenEndedFixtureHandoff(t, ctx, grant, assignment, launch.Delivery["outbox_id"], launch.Turn)
	} else if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment,
		OutboxID: launch.Delivery["outbox_id"], QueueID: launch.Turn, Payload: "Fixture file after confirmed interruption",
		Kind: store.CommittedArtifactGate, Outcome: "UNKNOWN", Digest: "sha256:" + digest}); err != nil {
		t.Fatal(err)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, assignment.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var peer store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": workspace.ID, "task_id": target.TaskID, "expected_version": target.Version,
	}, &peer); err != nil || peer.State != "PRESERVED" {
		t.Fatalf("integration peer capture failed: %+v, %v", peer, err)
	}
	if openEnded {
		var found bool
		peer, found, err = db.WorkspaceArtifactCapture(workspace)
		if err != nil || !found || peer.ScopeJSON == "" {
			t.Fatalf("could not reload the exact peer manifest: %+v %v", peer, err)
		}
	}
	return mixedFixtureDelivery{workspace: workspace, capture: peer, assignment: assignment,
		reservation: launch.Reservation.ID, turn: launch.Turn, outbox: launch.Delivery["outbox_id"]}
}

func checkMixedOpenEndedIntegration(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, root string, repairedReview store.NativeReviewArtifact,
	repair store.WorkspaceArtifactCapture, closed store.CaptureRepairCloseout, peer store.WorkspaceArtifactCapture, writer string, team store.TeamInstance,
) {
	t.Helper()
	harness, git, base := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), grant.ArtifactGitExecutable, grant.WorkspacePrepareBase
	run := func(exe string, args ...string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, exe, args...).CombinedOutput(); err != nil {
			t.Fatalf("disposable command %s: %v %s", args[0], err, output)
		}
	}
	review := approveMixedOpenEndedFixture(t, ctx, db, grant, control, peer, writer, root, "mixed-open-ended-peer", mixedPeerPath, mixedPeerBytes, "peer-content", run)
	run(git, "-C", root, "update-ref", grant.IntegrationTarget, base)
	var prepared struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": "prepare-open-ended-repair-and-peer", "left_workspace_id": repair.WorkspaceID,
		"right_workspace_id": peer.WorkspaceID, "target_revision": base,
	}, &prepared); err != nil || prepared.Candidate.State != "READY" {
		t.Fatalf("open-ended pair preparation: %+v, %v", prepared, err)
	}
	candidate := prepared.Candidate
	request := map[string]string{"candidate_id": candidate.ID, "candidate_revision": candidate.Revision}
	var result struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_check", request, &result); err != nil || result.Candidate.State != "VERIFIED" {
		t.Fatalf("open-ended pair pinned check: %+v, %v", result, err)
	}
	promote := []string{"integration", "promote", "--project-root", root, "--git", git, "--id", candidate.ID,
		"--revision", candidate.Revision, "--target", grant.IntegrationTarget, "--base", base, "--confirm-exclusive-git-custody", "--confirm"}
	if output, err := exec.CommandContext(ctx, harness, append(promote, openEndedFixtureCheckFlags()...)...).CombinedOutput(); err == nil ||
		!strings.Contains(string(output), "every approved named check") {
		t.Fatalf("promotion without the peer check: %v %s", err, output)
	}
	flags := append(openEndedFixtureCheckFlags(), "--passed-git-check", "peer-content")
	run(harness, append(promote, flags...)...)
	accept := func() (store.IntegrationAcceptance, error) {
		var accepted store.IntegrationAcceptance
		err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", request, &accepted)
		return accepted, err
	}
	for _, source := range []store.WorkspaceArtifactCapture{repair, peer} {
		run(git, "-C", root, "update-ref", source.Ref, base, source.Revision)
		if _, err := accept(); err == nil {
			t.Fatalf("accepted after original capture ref %s drifted", source.Ref)
		}
		run(git, "-C", root, "update-ref", source.Ref, source.Revision, base)
	}
	accepted, err := accept()
	if err != nil || accepted.LeftEvidence != closed.EvidenceID || accepted.RightEvidence == "" ||
		accepted.ContinuationEvidence() != accepted.RightEvidence || accepted.Revision != candidate.Revision {
		t.Fatalf("accept exact mixed open-ended candidate: %+v %v", accepted, err)
	}
	if replay, err := accept(); err != nil || replay != accepted {
		t.Fatalf("open-ended pair acceptance replay changed evidence: %+v %v", replay, err)
	}
	if state, err := db.StatusForProject(team.Stages[0].TaskID, grant.ProjectID); err != nil || state["state"] != core.Ready {
		t.Fatalf("dependent did not release after peer acceptance: %+v %v", state, err)
	}
	if _, err := db.CoordinatorNativeReviewArtifact(grant, repairedReview.TaskID, repairedReview.EvidenceID); err != nil {
		t.Fatalf("original protected repaired review is no longer readable: %v", err)
	}
	t.Logf("Combined open-ended candidate %s kept protected repair evidence and accepted the pending peer at %s", accepted.CandidateID, accepted.Revision)
	retireDeliveryReviewer(t, ctx, control, review)
	retireDeliveryWriter(t, ctx, db, grant, control, peer)
	checkOpenEndedGuideIntegration(t, ctx, db, grant, control, root, candidate, repair, peer, accepted, team, run)
}

func approveMixedOpenEndedFixture(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, writer, root, request, path, content, check string,
	run func(string, ...string),
) captureReviewRun {
	t.Helper()
	review := checkFreshCapturedReview(t, ctx, db, grant, control, writer, capture, "", request, false, false, nil)
	checkProductiveWriterFile(t, filepath.Join(review.Workspace.Directory, path), content)
	attestMixedOpenEndedFixture(t, ctx, db, grant, control, review, capture.Revision, root, check, run)
	return review
}

func attestMixedOpenEndedFixture(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, review captureReviewRun, revision, root, check string, run func(string, ...string),
) {
	t.Helper()
	claim, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: review.Assignment, OutboxID: review.OutboxID, QueueID: review.TurnID,
		Payload: "Exact file fixture review", Kind: store.IndependentReviewGate, Outcome: "PASS",
		ReviewText: "Read the pinned snapshot and verified the reviewed file's exact content.",
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CoordinatorNativeReviewArtifact(grant, review.Assignment.TaskID, claim["review_artifact_id"])
	if err != nil || report.SnapshotRevision != revision {
		t.Fatalf("could not bind the exact report: %+v %v", report, err)
	}
	stopCaptureFixtureTurn(t, ctx, grant, control, review.Workspace, review.ReservationID,
		review.Assignment.SessionID, review.TurnID, "coordinator_interrupt_reviewer")
	var settled map[string]string
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_capture_review", map[string]string{
		"reservation_id": review.ReservationID, "evidence_id": report.EvidenceID,
	}, &settled); err != nil {
		t.Fatal(err)
	}
	attester := core.NewID()
	if err := db.EnrollSessionForProjectRole(attester, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	run(os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), "task", "approve-review", "--project-root", root, "--git", grant.ArtifactGitExecutable, "--task", report.TaskID,
		"--expected-version", fmt.Sprint(report.Version), "--reviewer", attester, "--revision", revision,
		"--evidence", report.EvidenceID, "--review-sha256", report.SHA256,
		"--submitted-artifact", "--explanation", "Independently checked the exact fixture file", "--passed-git-check", check, "--confirm")
}

const mixedGuidePath = "GUIDE.md"
const mixedGuideContent = "Use Add for signed integers. The fixture example adds 13 and -6 to get 7.\n"

func checkOpenEndedGuideIntegration(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, root string, pair store.IntegrationCandidate, repair, peer store.WorkspaceArtifactCapture,
	acceptedPair store.IntegrationAcceptance, team store.TeamInstance, run func(string, ...string),
) {
	t.Helper()
	var w store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{
		"request_id": "mixed-guide-worktree",
	}, &w); err != nil || w.State != "READY" {
		t.Fatalf("prepare guide worktree: %+v, %v", w, err)
	}
	stage := team.Stages[0]
	status, err := db.StatusForProject(stage.TaskID, grant.ProjectID)
	version, ok := status["version"].(int)
	if err != nil || !ok || version < 1 || status["state"] != core.Ready {
		t.Fatalf("guide stage did not recover its accepted prerequisites: %+v, %v", status, err)
	}
	args := map[string]any{"request_id": "launch-mixed-guide", "workspace_id": w.ID, "task_id": stage.TaskID, "expected_version": version}
	delivered := captureMixedFixtureInput(t, ctx, db, grant, control, args, mixedGuidePath, mixedGuideContent, true)
	workspace, guide := delivered.workspace, delivered.capture
	if workspace.BaseRevision != pair.TargetRevision || workspace.BaseRevision == pair.Revision {
		t.Fatalf("guide did not preserve its original base: %+v", workspace)
	}
	var inputs struct {
		TargetRevision  string                   `json:"target_revision"`
		OtherBaseInputs []store.IntegrationInput `json:"other_base_inputs"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_inputs", map[string]any{}, &inputs); err != nil ||
		inputs.TargetRevision != pair.Revision || !slices.ContainsFunc(inputs.OtherBaseInputs, func(input store.IntegrationInput) bool {
		return input.WorkspaceID == guide.WorkspaceID && input.Revision == guide.Revision && input.BaseRevision == workspace.BaseRevision
	}) {
		t.Fatalf("coordinator did not discover the guide against the advanced target: %+v, %v", inputs, err)
	}
	review := approveMixedOpenEndedFixture(t, ctx, db, grant, control, guide, delivered.assignment.SessionID, root,
		"mixed-open-ended-guide-review", mixedGuidePath, mixedGuideContent, "guide-example", run)

	var prepared struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": "prepare-open-ended-guide", "left_workspace_id": guide.WorkspaceID, "target_revision": pair.Revision,
	}, &prepared); err != nil || prepared.Candidate.State != "READY" || prepared.Candidate.Revision == guide.Revision {
		t.Fatalf("open-ended guide preparation on an advanced target: %+v, %v", prepared, err)
	}
	candidate := prepared.Candidate
	request := map[string]string{"candidate_id": candidate.ID, "candidate_revision": candidate.Revision}
	var checked struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_check", request, &checked); err != nil ||
		checked.Candidate.State != "VERIFIED" {
		t.Fatalf("pinned check on the three-lane revision: %+v, %v", checked, err)
	}
	run(os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), "integration", "promote", "--project-root", root,
		"--git", grant.ArtifactGitExecutable, "--id", candidate.ID, "--revision", candidate.Revision, "--target", candidate.TargetRef,
		"--base", pair.Revision, "--passed-git-check", "guide-example", "--confirm-exclusive-git-custody", "--confirm")
	var accepted store.IntegrationAcceptance
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", request, &accepted); err != nil ||
		accepted.LeftEvidence == "" || accepted.Revision != candidate.Revision {
		t.Fatalf("protected guide acceptance lost the final revision: %+v, %v", accepted, err)
	}
	retireDeliveryReviewer(t, ctx, control, review)
	writer := retireDeliveryWriter(t, ctx, db, grant, control, guide)
	validator := launchDeliveryValidator(t, ctx, control, guide, candidate.Revision, team.Stages[1].TaskID, review.Assignment.SessionID, writer)
	checkProductiveWriterFile(t, filepath.Join(validator.Workspace.Directory, mixedGuidePath), mixedGuideContent)
	verifyOpenEndedBatchFixture(t, ctx, validator.Workspace.Directory, false)
	attestMixedOpenEndedFixture(t, ctx, db, grant, control, validator, candidate.Revision, root, "guide-example", run)
	retireDeliveryReviewer(t, ctx, control, validator)
	completeDeliveryMission(t, ctx, control)
	checkCoordinatorAcceptedOpenEndedFiles(t, ctx, control, guide, accepted)
	checkCoordinatorAcceptedOpenEndedFiles(t, ctx, control, peer, store.IntegrationAcceptance{LeftEvidence: acceptedPair.RightEvidence, Revision: pair.Revision})
	checkCoordinatorAcceptedOpenEndedFiles(t, ctx, control, repair, store.IntegrationAcceptance{LeftEvidence: acceptedPair.LeftEvidence, Revision: repair.Revision})
	for _, capture := range []store.WorkspaceArtifactCapture{repair, peer, guide} {
		manifest, err := capture.OpenEndedMeasurement()
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range manifest.Files {
			got, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "show", candidate.Revision+":"+file.Path).Output()
			if err != nil || fmt.Sprintf("%x", sha256.Sum256(got)) != file.SHA256 {
				t.Fatalf("final integrated revision lost %q: %v", file.Path, err)
			}
		}
	}
	t.Logf("Advanced target %s to %s, preserved all three lanes, and retrieved each accepted artifact after worktree removal", pair.Revision, candidate.Revision)
}
