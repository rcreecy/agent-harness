package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func checkNativeReviewContinuation(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, revision string) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reviewer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": "review-next"}, &reviewer); err != nil || reviewer.State != store.NativeWorkerObserved {
		t.Fatalf("native reviewer setup: %+v, %v", reviewer, err)
	}
	_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Review the draft", store.IndependentReviewGate, core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, next, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Read the approved draft", store.IndependentReviewGate, core.RoleReviewer, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	const writer, text = "fixture-draft-writer", "Draft preserved through the approval transaction.\n"
	if err := db.EnrollSessionForProjectRole(writer, grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, writer, grant.ProjectID, task.Version, "fixture-draft")
	if err != nil {
		t.Fatal(err)
	}
	const queue = "fixture-draft-queue"
	if err := db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
		t.Fatal(err)
	}
	handoff, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: a, OutboxID: outbox, QueueID: queue,
		Receipt: "sha256:fixture", Payload: "draft complete", Kind: store.IndependentReviewGate, Outcome: "PASS", ReviewText: text})
	if err != nil {
		t.Fatal(err)
	}
	evidence := handoff["evidence_id"]
	args := map[string]string{"evidence_id": evidence}
	const operation = "coordinator_continue_approved_review"
	if err := callProductiveCoordinator(ctx, control, operation, args, nil); err == nil {
		t.Fatal("worker claim authorized continuation before approval")
	}
	var submitted store.NativeReviewArtifact
	if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{"task_id": task.ID, "evidence_id": evidence}, &submitted); err != nil || submitted.Text != text {
		t.Fatalf("review readback: %+v, %v", submitted, err)
	}
	inject, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	if _, err := inject.Exec(`CREATE TRIGGER fixture_fail_review_batch BEFORE UPDATE OF results ON mission_dispatch_batches
		WHEN OLD.request_id LIKE 'review-capacity-%' AND OLD.results='[]' BEGIN SELECT RAISE(ABORT,'fixture interrupted review bookkeeping'); END`); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, harness, "task", "approve-review", "--project-root", binding.Manifest.ProjectRoot, "--task", task.ID,
		"--expected-version", fmt.Sprint(submitted.Version), "--evidence", evidence, "--reviewer", reviewer.NativeSessionID,
		"--revision", revision, "--git", git, "--review-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte(text))),
		"--submitted-artifact", "--share-with-dependents", "--explanation", "fixture approval", "--continue", "--confirm")
	cmd.Dir = binding.Manifest.ProjectRoot
	var approved struct {
		State   string `json:"state"`
		Status  string `json:"continuation_status"`
		Request string `json:"continuation_request_id"`
	}
	if out, err := cmd.CombinedOutput(); err != nil || json.Unmarshal(out, &approved) != nil || approved.State != core.Accepted ||
		approved.Status != "UNCONFIRMED" || approved.Request != store.ReviewCapacityRequestID(evidence) {
		t.Fatalf("approval did not preserve its interrupted continuation: %s, %v", out, err)
	}
	if _, err := inject.Exec(`DROP TRIGGER fixture_fail_review_batch`); err != nil {
		t.Fatal(err)
	}
	// A stale activation snapshot cannot submit any fresh capacity slot.
	current, err := BindCoordinator(binding.Manifest.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(current.Manifest.StateRoot, "manifest.json")
	changed := current.Manifest
	changed.DispatchMode = "CANARY"
	changed.TaskCanaryVerified = false
	if err := writeManifest(manifestPath, changed); err != nil {
		t.Fatal(err)
	}
	batchReservation, err := db.ReserveReviewDispatchBatch(grant, evidence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := continueDelegatedMissionWithSlot(current.Manifest, grant, batchReservation.NextSlot(), nil, true); err == nil {
		t.Fatal("stale activation snapshot authorized capacity dispatch")
	}
	if err := writeManifest(manifestPath, current.Manifest); err != nil {
		t.Fatal(err)
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var inventory struct {
		Pending []store.PendingReviewContinuation `json:"pending_review_continuations"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &inventory); err != nil || len(inventory.Pending) != 1 ||
		inventory.Pending[0] != (store.PendingReviewContinuation{TaskID: task.ID, EvidenceID: evidence}) {
		t.Fatalf("fresh connection lost pending approval: %+v, %v", inventory, err)
	}
	var batch, replay store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &batch); err != nil || len(batch.Results) != 2 {
		t.Fatalf("approval continuation did not recover dispatch and capacity decision: %+v, %v", batch, err)
	}
	assignment, nextOutbox, nextQueue := productiveTaskDispatch(t, batch.Results[0], next.ID, reviewer.NativeSessionID)
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &replay); err != nil || store.Marshal(replay) != store.Marshal(batch) {
		t.Fatalf("approval replay changed dispatch: %+v, %v", replay, err)
	}
	if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
		snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatalf("expected exactly one native successor assignment and receipt: %+v, %v", snapshot.NativeDelivery, err)
	}
	inventory.Pending = nil
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &inventory); err != nil || len(inventory.Pending) != 0 {
		t.Fatalf("completed review continuation remained pending: %+v, %v", inventory, err)
	}
	t.Logf("approval %s recovered one native queue %s and assignment %s from outbox %s after injected interruption", evidence, nextQueue, assignment.ID, nextOutbox)
}
