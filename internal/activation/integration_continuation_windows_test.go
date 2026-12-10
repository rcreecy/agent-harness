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
	t.Logf("integration %s with %d input(s) preserved acceptance %s and one successor queue %s across interrupted bookkeeping", c.ID, len(inputs), evidence, queue)
}
