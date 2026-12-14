package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func checkMixedRepairIntegration(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver,
	root string, revised store.WorkspaceArtifactCapture, closed store.CaptureRepairCloseout,
) {
	t.Helper()
	const path = "integration-peer.txt"
	const contents = "Independent integration fixture.\n"
	const successorPath, successorBytes = "successor.txt", "Fresh integration successor fixture.\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	successorDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(successorBytes)))
	args := prepareFreshFixturePeer(t, ctx, db, grant, control, "mixed-integration-peer", store.WorkspaceArtifactCapture{
		Path: path, SHA256: digest,
	})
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
	if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment,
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
	var definition store.TeamDefinition
	profiles := map[string]store.AgentDefinitionRef{
		"implement": {Name: "fresh-engineer", Version: 1},
		"validate":  {Name: "capture-reviewer", Version: 1},
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_team_publish_reference", map[string]any{
		"name": "integration-successor", "expected_version": 0, "reference": "software-development", "reference_version": 2,
		"agents_by_stage": profiles, "artifact": store.TeamStageArtifact{Path: successorPath, ExpectedSHA256: successorDigest},
	}, &definition); err != nil || len(definition.Stages) != 2 || definition.Stages[0].FreshWorkspace != "GIT_WORKTREE" ||
		definition.Stages[1].FreshWorkspace != "READ_ONLY_SNAPSHOT" {
		t.Fatalf("could not publish the fresh development reference: %+v, %v", definition, err)
	}
	var team store.TeamInstance
	if err := callProductiveCoordinator(ctx, control, "coordinator_team_instantiate", map[string]any{
		"request_id": "mixed-integration-consumer", "name": definition.Name, "definition_name": definition.Name,
		"definition_version": definition.Version, "objective": "Consume both integrated fixture outputs",
		"prerequisites": []string{revised.TaskID, peer.TaskID},
	}, &team); err != nil || len(team.Stages) != 2 || team.Stages[0].State != core.Pending {
		t.Fatalf("integration dependent did not wait for pending peer: %+v, %v", team, err)
	}
	dependent := team.Stages[0]
	for _, stage := range team.Stages {
		if err := callProductiveCoordinator(ctx, control, "coordinator_task_set_priority", map[string]any{
			"task_id": stage.TaskID, "expected_version": stage.Version, "priority": 10,
		}, &stage); err != nil {
			t.Fatalf("could not prioritize the fresh successor stages: %v", err)
		}
	}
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
		view.Work.Tasks[0].Profile != profiles["implement"] || view.Work.Tasks[0].WorkspaceStrategy != "GIT_WORKTREE" {
		t.Fatalf("integration did not surface its fresh successor: %+v, %v", view.Work, err)
	}
	pick := view.Work.Tasks[0]
	var successorWorkspace store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{
		"request_id": "prepare-fresh-integration-successor",
	}, &successorWorkspace); err != nil || successorWorkspace.State != "READY" {
		t.Fatalf("could not prepare the successor's workspace: %+v, %v", successorWorkspace, err)
	}
	launchArgs := map[string]any{"task_id": pick.TaskID, "expected_version": pick.ExpectedVersion,
		"workspace_id": successorWorkspace.ID, "request_id": "launch-fresh-integration-successor"}
	var successor, launchReplay struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", launchArgs, &successor); err != nil ||
		successor.Reservation.State != store.NativeWorkerObserved || successor.Turn == "" || successor.Reservation.NativeSessionID == assignment.SessionID {
		t.Fatalf("could not continue with a distinct fresh writer: %+v, %v", successor, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", launchArgs, &launchReplay); err != nil ||
		launchReplay.Reservation.ID != successor.Reservation.ID || launchReplay.Turn != successor.Turn {
		t.Fatalf("fresh successor changed on replay: %+v, %v", launchReplay, err)
	}
	successorAssignment := core.Assignment{ID: successor.Delivery["assignment_id"], TaskID: pick.TaskID,
		SessionID: successor.Reservation.NativeSessionID, Generation: successor.Generation}
	status, err := db.DirectiveStatusForWorker(grant.ProjectID, successorAssignment, successor.Delivery["outbox_id"])
	pinned, ok := status["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || pinned.Execution == nil || pinned.Execution.Workflow != definition.Name ||
		pinned.Execution.WorkflowVersion != definition.Version || len(pinned.Prerequisites) != 2 {
		t.Fatalf("fresh successor lost the workflow or accepted inputs: %+v, %v", status, err)
	}
	for _, input := range pinned.Prerequisites {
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
	target, err = db.CommittedArtifactTarget(grant.ProjectID, successorAssignment.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var successorCapture store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": successorWorkspace.ID, "task_id": successorAssignment.TaskID, "expected_version": target.Version,
	}, &successorCapture); err != nil || successorCapture.State != "PRESERVED" {
		t.Fatalf("could not capture the fresh successor artifact: %+v, %v", successorCapture, err)
	}
	if _, err := db.CoordinatorAcceptCommittedArtifact(grant, target, store.CommittedArtifactObservation{
		Path: successorPath, Revision: successorCapture.Revision, SHA256: successorDigest, Size: int64(len(successorBytes)),
	}, func() error {
		output, err := exec.CommandContext(ctx, git, "-C", root, "rev-parse", "--verify", successorCapture.Ref).Output()
		if err != nil || strings.TrimSpace(string(output)) != successorCapture.Revision {
			return fmt.Errorf("successor capture ref changed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Work.State != "READY" || len(view.Work.Tasks) == 0 || view.Work.Tasks[0].TaskID != team.Stages[1].TaskID ||
		view.Work.Tasks[0].BaseRevision != successorCapture.Revision {
		t.Fatalf("validator planner lost the accepted implementation revision: %+v, %v", view.Work, err)
	}
	validator := view.Work.Tasks[0]
	snapshotArgs := map[string]string{"request_id": "prepare-reference-validator", "source_workspace_id": peer.WorkspaceID, "review_task_id": validator.TaskID}
	var snapshot store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err == nil ||
		!strings.Contains(err.Error(), "capture snapshot must match the accepted artifact revision") {
		t.Fatalf("validator did not reject a different preserved revision: %+v, %v", snapshot, err)
	}
	snapshotArgs["source_workspace_id"] = successorCapture.WorkspaceID
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err != nil ||
		snapshot.State != "READY" || snapshot.BaseRevision != successorCapture.Revision {
		t.Fatalf("could not prepare the accepted implementation snapshot: %+v, %v", snapshot, err)
	}
	checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, successorPath), successorBytes)
	var validation struct {
		Turn string `json:"started_turn_id"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", map[string]any{
		"request_id": "launch-reference-validator", "workspace_id": snapshot.ID, "task_id": validator.TaskID,
		"expected_version": validator.ExpectedVersion,
	}, &validation); err != nil || validation.Turn == "" {
		t.Fatalf("could not start fresh validation of the accepted revision: %+v, %v", validation, err)
	}
	t.Logf("development reference started validator turn %s on the exact accepted successor revision %s",
		validation.Turn, successorCapture.Revision)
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
