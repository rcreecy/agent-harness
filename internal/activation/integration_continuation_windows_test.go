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
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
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
	dependent, err := db.CoordinatorAdmitTask(grant, "mixed-integration-consumer", "Consume both integrated fixture outputs", "TEST",
		core.RoleReviewer, []string{revised.TaskID, peer.TaskID})
	if err != nil || dependent.State != core.Pending {
		t.Fatalf("integration dependent did not wait for pending peer: %+v, %v", dependent, err)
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
	state, err := db.StatusForProject(dependent.ID, grant.ProjectID)
	if err != nil || state["state"] != core.Ready {
		t.Fatalf("mixed integration did not release the downstream task: %+v, %v", state, err)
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
		candidate.ID, candidate.Revision, closed.EvidenceID, revised.Revision, result.Acceptance.LeftEvidence, dependent.ID)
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
