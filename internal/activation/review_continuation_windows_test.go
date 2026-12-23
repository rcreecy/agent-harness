package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

const reviewSuccessorFile = "successor.txt"
const reviewSuccessorText = "The reviewed draft released this isolated successor.\n"

func checkNativeReviewContinuation(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, revision string, productive bool) {
	t.Helper()
	mode := os.Getenv("AGENT_HARNESS_REVIEW_CONTINUATION_PROBE")
	productiveReplacement := productive && os.Getenv(productiveTaskWriter) == productiveReplacementSuccessor
	replacementTrial := productiveReplacement || !productive && (mode == "replacement" || mode == "replacement-reserved")
	reservedTrial := !productive && mode == "replacement-reserved"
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
	role, objective := core.RoleReviewer, "Read the approved draft"
	if productive {
		role = core.RoleImplementation
		objective = fmt.Sprintf("Use apply_patch first to create %s in your cwd with the exact contents %q. Then use Agent Harness task_delivery_status with the provided IDs. No shell or networking.", reviewSuccessorFile, reviewSuccessorText)
	}
	_, next, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, objective, store.IndependentReviewGate, role, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	worker := reviewer
	var observer *productiveTaskObserver
	if productive && !productiveReplacement {
		var workspace store.Workspace
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "approved-successor-workspace"}, &workspace); err != nil || workspace.State != "READY" {
			t.Fatalf("prepare successor workspace: %+v, %v", workspace, err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{
			"request_id": "approved-successor-worker", "workspace_id": workspace.ID, "task_id": next.ID, "expected_version": next.Version,
		}, &worker); err != nil || worker.State != store.NativeWorkerObserved || worker.WorkspaceID != workspace.ID {
			t.Fatalf("provision dependency-pending writer: %+v, %v", worker, err)
		}
		observer, err = connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = observer.conn.CloseNow() })
		observer.threadID = worker.NativeSessionID
		observer.writerArtifact = filepath.Join(workspace.Directory, reviewSuccessorFile)
		if err := observer.attach(ctx, workspace.Directory); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(observer.writerArtifact); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("successor output existed before review approval")
		}
		if status, err := db.StatusForProject(next.ID, grant.ProjectID); err != nil || status["state"] != core.Pending {
			t.Fatalf("provisioning changed pending task eligibility: %+v, %v", status, err)
		}
		rotate := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot,
			"--mission", grant.MissionID, "--expected-version", fmt.Sprint(grant.Version), "--max-concurrency", fmt.Sprint(grant.MaxConcurrency),
			"--dispatch-codex", grant.CodexExecutable, "--worker-socket", grant.NativeSocket, "--artifact-git", git,
			"--writable-worker-profile", grant.WritableCodexProfile, "--workspace-writers", "--confirm")
		var replacement struct{ Grant store.CoordinatorGrant }
		if out, err := rotate.CombinedOutput(); err != nil || json.Unmarshal(out, &replacement) != nil || replacement.Grant.Version != grant.Version+1 {
			t.Fatalf("rotate writer grant: %s, %v", out, err)
		}
		const adopt = "coordinator_adopt_unassigned_writer"
		args := map[string]string{"reservation_id": worker.ID}
		if err := callProductiveCoordinator(ctx, control, adopt, args, nil); err == nil {
			t.Fatal("old coordinator connection adopted a native workspace writer")
		}
		grant = replacement.Grant
		control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), false)
		var inventory struct {
			Writers []store.UnassignedWriterRecovery `json:"unassigned_writer_recoveries"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &inventory); err != nil || len(inventory.Writers) != 1 ||
			inventory.Writers[0] != (store.UnassignedWriterRecovery{ReservationID: worker.ID, TaskID: next.ID, WorkspaceID: workspace.ID}) {
			t.Fatalf("replacement grant did not discover exact pending writer: %+v, %v", inventory, err)
		}
		var adopted, replay store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, control, adopt, args, &adopted); err != nil || adopted.GrantVersion != grant.Version ||
			adopted.ProvisionGrantVersion != grant.Version-1 || adopted.ProvisionCoordinatorSessionID != worker.CoordinatorSessionID ||
			adopted.NativeSessionID != worker.NativeSessionID || adopted.WorkspaceID != worker.WorkspaceID {
			t.Fatalf("replace grant's exact writer binding: %+v, %v", adopted, err)
		}
		if err := callProductiveCoordinator(ctx, control, adopt, args, &replay); err != nil || adopted != replay {
			t.Fatalf("unassigned writer recovery did not replay: %+v, %v", replay, err)
		}
		t.Logf("replacement grant %d adopted idle writer %s for dependency-pending task %s and worktree %s", grant.Version, worker.NativeSessionID, next.ID, workspace.ID)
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
	var unapproved store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, operation, args, &unapproved); err == nil {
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
	trigger := `CREATE TRIGGER fixture_fail_review_batch BEFORE UPDATE OF results ON mission_dispatch_batches
		WHEN OLD.request_id LIKE 'review-capacity-%' AND OLD.results='[]' BEGIN SELECT RAISE(ABORT,'fixture interrupted review bookkeeping'); END`
	if replacementTrial && !reservedTrial {
		trigger = `CREATE TRIGGER fixture_fail_review_batch BEFORE INSERT ON mission_dispatch_batches
			WHEN NEW.request_id LIKE 'review-capacity-%' BEGIN SELECT RAISE(ABORT,'fixture interrupted before reservation'); END`
	}
	if _, err := inject.Exec(trigger); err != nil {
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
	if replacementTrial {
		checkReviewReplacement(t, ctx, harness, git, binding, db, grant, control, task.ID, next.ID, evidence, revision, reservedTrial, productiveReplacement)
		return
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
	if _, err := continueDelegatedMissionWithSlot(current.Manifest, grant, batchReservation.NextSlot(), nil, true, nil); err == nil {
		t.Fatal("stale activation snapshot authorized capacity dispatch")
	}
	if err := writeManifest(manifestPath, current.Manifest); err != nil {
		t.Fatal(err)
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), !productive)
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
	assignment, nextOutbox, nextQueue := productiveTaskDispatch(t, batch.Results[0], next.ID, worker.NativeSessionID)
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &replay); err != nil || store.Marshal(replay) != store.Marshal(batch) {
		t.Fatalf("approval replay changed dispatch: %+v, %v", replay, err)
	}
	if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
		snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatalf("expected exactly one native successor assignment and receipt: %+v, %v", snapshot.NativeDelivery, err)
	}
	var finalized store.ReviewContinuationReadback
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_review_continuation_status", args, &finalized); err != nil ||
		finalized.State != "BATCH_FINALIZED" || len(finalized.Deliveries) != 1 ||
		finalized.Deliveries[0]["state"] != "SUBMITTED_UNKNOWN" || finalized.Deliveries[0]["queued_message_id"] != nextQueue {
		t.Fatalf("finalized batch readback lost the unconfirmed delivery: %+v, %v", finalized, err)
	}
	inventory.Pending = nil
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &inventory); err != nil || len(inventory.Pending) != 0 {
		t.Fatalf("completed review continuation remained pending: %+v, %v", inventory, err)
	}
	t.Logf("approval %s recovered one native queue %s and assignment %s from outbox %s after injected interruption", evidence, nextQueue, assignment.ID, nextOutbox)
	if productive {
		var replay store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, fresh, "coordinator_adopt_unassigned_writer", map[string]string{"reservation_id": worker.ID}, &replay); err != nil ||
			replay.NativeSessionID != worker.NativeSessionID || replay.GrantVersion != grant.Version || replay.ProvisionGrantVersion != worker.GrantVersion {
			t.Fatalf("lost adoption reply was not recoverable after successor assignment: %+v, %v", replay, err)
		}
		for observer.completed.ID == "" {
			if _, err := observer.receive(ctx); err != nil {
				if !errors.Is(err, errProductiveNativeApproval) && !errors.Is(err, errProductiveNativeApprovalWait) {
					t.Fatal(err)
				}
				break
			}
		}
		if observer.started.ID == "" || observer.fileChanges != 1 {
			t.Fatalf("successor did not produce the exact file in an observed native turn: %s", worker.NativeSessionID)
		}
		checkProductiveWriterFile(t, observer.writerArtifact, reviewSuccessorText)
		if _, err := os.Lstat(filepath.Join(binding.Manifest.ProjectRoot, reviewSuccessorFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("successor output crossed into the primary checkout")
		}
		var status WorkerStatus
		if err := callProductiveCoordinator(ctx, fresh, "coordinator_worker_status", map[string]string{"reservation_id": worker.ID}, &status); err != nil ||
			status.Execution != "WAITING_ON_APPROVAL" || status.Observation == nil || status.Observation.Turn == nil ||
			status.Observation.Turn.ID != observer.started.ID || status.Observation.Turn.Status != "inProgress" {
			t.Fatalf("successor approval wait could not be verified: %+v, %v", status, err)
		}
		t.Logf("signed-in successor %s produced its exact isolated file in turn %s and reached native approval", worker.NativeSessionID, observer.started.ID)
	}
}
func checkReviewReplacement(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver, taskID, nextID, evidence, revision string, reserved, productive bool,
) {
	t.Helper()
	wantTask, wantLive := core.Ready, 0
	if reserved {
		wantTask, wantLive = core.Assigned, 1
	}
	if status, err := db.StatusForProject(nextID, grant.ProjectID); err != nil || status["state"] != wantTask {
		t.Fatalf("approval did not release the successor before dispatch: %+v, %v", status, err)
	}
	if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != wantLive {
		t.Fatalf("approval fault left an unexpected live assignment: %+v, %v", snapshot.AssignmentCapacity, err)
	}
	pool, base := "", ""
	if productive {
		pool, base = filepath.Join(filepath.Dir(binding.Manifest.ProjectRoot), "wt"), revision
		if err := os.Mkdir(pool, 0700); err != nil {
			t.Fatal(err)
		}
	}
	replacement := replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, pool, base)
	const operation = "coordinator_continue_approved_review"
	const readback = "coordinator_review_continuation_status"
	args := map[string]string{"evidence_id": evidence}
	var batch store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, operation, args, &batch); err == nil {
		t.Fatal("displaced connection could reserve the approval continuation")
	}
	var status store.ReviewContinuationReadback
	if err := callProductiveCoordinator(ctx, control, readback, args, &status); err == nil {
		t.Fatal("displaced connection still read approval continuation receipts")
	}
	grant = replacement
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), !productive)
	var inventory struct {
		Pending []store.PendingReviewContinuation `json:"pending_review_continuations"`
		Status  string                            `json:"pending_review_continuations_status"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &inventory); err != nil || len(inventory.Pending) != 1 ||
		inventory.Pending[0] != (store.PendingReviewContinuation{TaskID: taskID, EvidenceID: evidence, PriorGrant: true, Unstarted: !reserved}) {
		t.Fatalf("replacement did not discover the unstarted continuation: %+v, %v", inventory, err)
	}
	if reserved {
		if err := callProductiveCoordinator(ctx, fresh, operation, args, &batch); err == nil {
			t.Fatal("replacement resumed an already reserved prior-grant batch")
		}
		if err := callProductiveCoordinator(ctx, fresh, readback, args, &status); err != nil || status.State != "RESERVED" || len(status.Deliveries) != 1 {
			t.Fatalf("replacement did not recover the reserved batch receipt: %+v, %v", status, err)
		}
		var unrelated store.ReviewContinuationReadback
		if err := callProductiveCoordinator(ctx, fresh, readback, map[string]string{"evidence_id": core.NewID()}, &unrelated); err == nil {
			t.Fatal("replacement read a continuation from unrelated evidence")
		}
		delivery := status.Deliveries[0]
		a := core.Assignment{TaskID: nextID}
		generation, _ := delivery["generation"].(float64)
		a.Generation = int(generation)
		a.ID, _ = delivery["assignment_id"].(string)
		a.SessionID, _ = delivery["session_id"].(string)
		outbox, _ := delivery["outbox_id"].(string)
		receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, a, outbox)
		if err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] == "" ||
			delivery["state"] != receipt["state"] || delivery["queued_message_id"] != receipt["queued_message_id"] {
			t.Fatalf("replacement receipt did not match the durable successor: %+v, %+v, %v", delivery, receipt, err)
		}
		if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
			snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
			t.Fatalf("readback changed recorded dispatch or assignment: %+v, %v", snapshot.NativeDelivery, err)
		}
		t.Logf("replacement coordinator %s read reserved approval %s and original assignment %s, outbox %s, queue %s; batch adoption was denied",
			grant.SessionID, evidence, a.ID, outbox, receipt["queued_message_id"])
		return
	}
	var worker store.NativeWorkerReservation
	var observer *productiveTaskObserver
	if productive {
		worker, observer = provisionReplacementReviewSuccessor(t, ctx, binding, db, grant, fresh, nextID)
	} else if err := callProductiveCoordinator(ctx, fresh, "coordinator_provision_reviewer", map[string]string{"request_id": "replacement-successor"}, &worker); err != nil || worker.State != store.NativeWorkerObserved {
		t.Fatalf("replacement could not provision an eligible successor: %+v, %v", worker, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &batch); err != nil || len(batch.Results) != 2 || batch.RequestID != store.ReviewCapacityRequestID(evidence) {
		t.Fatalf("replacement did not reserve and dispatch the unstarted continuation: %+v, %v", batch, err)
	}
	assignment, outbox, queue := productiveTaskDispatch(t, batch.Results[0], nextID, worker.NativeSessionID)
	var replay store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &replay); err != nil || store.Marshal(batch) != store.Marshal(replay) {
		t.Fatalf("replacement continuation replay changed its outcome: %+v, %v", replay, err)
	}
	if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
		snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatalf("replacement did not retain exactly one successor queue receipt: %+v, %v", snapshot.NativeDelivery, err)
	}
	inventory.Pending = nil
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &inventory); err != nil || len(inventory.Pending) != 0 || inventory.Status == "UNKNOWN" {
		t.Fatalf("replacement continuation remained pending after dispatch: %+v, %v", inventory, err)
	}
	t.Logf("replacement coordinator %s grant %d recovered unstarted approval %s, dispatched successor assignment %s with outbox %s and queue %s, and replay preserved the exact batch",
		grant.SessionID, grant.Version, evidence, assignment.ID, outbox, queue)
	if productive {
		observeReplacementReviewSuccessor(t, ctx, binding, fresh, worker, observer, assignment, queue)
	}
}

func replaceManagedCoordinatorFixture(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, pool, base string, additionalGrantFlags ...string,
) store.CoordinatorGrant {
	t.Helper()
	native, err := nativecontrol.ProvisionPaused(ctx, grant.NativeSocket, binding.Manifest.ProjectRoot)
	if err != nil || native.State != nativecontrol.Observed || native.ThreadID == grant.SessionID {
		t.Fatalf("replacement coordinator identity was not observed: %+v, %v", native, err)
	}
	entry, err := SelfEnroll(binding.Manifest, native.ThreadID, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(binding.Manifest, entry.Code); err != nil {
		t.Fatal(err)
	}
	current, err := BindCoordinator(binding.Manifest.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	// Enrollment invalidates activation. Use the same disposable activation
	// fixtures as the original grant to exercise the actual replacement path.
	current.Manifest.DispatchMode = "ACTIVE"
	current.Manifest.CanaryVerified, current.Manifest.TaskCanaryVerified = true, true
	current.Manifest.NativeDelivery, current.Manifest.Scheduler = "PASS", "PASS"
	if err := writeManifest(filepath.Join(current.Manifest.StateRoot, "manifest.json"), current.Manifest); err != nil {
		t.Fatal(err)
	}
	rotateArgs := []string{"coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot,
		"--mission", grant.MissionID, "--expected-version", fmt.Sprint(grant.Version + 1), "--max-concurrency", fmt.Sprint(grant.MaxConcurrency),
		"--dispatch-codex", grant.CodexExecutable, "--worker-socket", grant.NativeSocket, "--artifact-git", git,
		"--writable-worker-profile", grant.WritableCodexProfile, "--workspace-writers", "--confirm"}
	if pool != "" {
		rotateArgs = append(rotateArgs, "--workspace-pool", pool, "--workspace-base", base)
	}
	rotateArgs = append(rotateArgs, additionalGrantFlags...)
	rotate := exec.CommandContext(ctx, harness, rotateArgs...)
	var replacement struct{ Grant store.CoordinatorGrant }
	if out, err := rotate.CombinedOutput(); err != nil || json.Unmarshal(out, &replacement) != nil || replacement.Grant.Version != grant.Version+2 ||
		replacement.Grant.SessionID != native.ThreadID {
		t.Fatalf("replace the managed coordinator grant: %s, %v", out, err)
	}
	return replacement.Grant
}

func provisionReplacementReviewSuccessor(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, task string,
) (store.NativeWorkerReservation, *productiveTaskObserver) {
	t.Helper()
	var workspace store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "review-replacement-workspace"}, &workspace); err != nil || workspace.State != "READY" {
		t.Fatalf("replacement did not prepare the successor worktree: %+v, %v", workspace, err)
	}
	status, err := db.StatusForProject(task, grant.ProjectID)
	version, _ := status["version"].(int)
	if err != nil || version < 1 || status["state"] != core.Ready {
		t.Fatalf("replacement could not read the released successor version: %+v, %v", status, err)
	}
	var worker store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{
		"request_id": "replacement-successor", "workspace_id": workspace.ID, "task_id": task, "expected_version": version,
	}, &worker); err != nil || worker.State != store.NativeWorkerObserved || worker.WorkspaceID != workspace.ID {
		t.Fatalf("replacement did not provision the exact successor writer: %+v, %v", worker, err)
	}
	observer, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = observer.conn.CloseNow() })
	observer.threadID, observer.writerArtifact = worker.NativeSessionID, filepath.Join(workspace.Directory, reviewSuccessorFile)
	if err := observer.attach(ctx, workspace.Directory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(observer.writerArtifact); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replacement successor output existed before dispatch")
	}
	return worker, observer
}

func observeReplacementReviewSuccessor(t *testing.T, ctx context.Context, binding CoordinatorBinding, control *productiveTaskObserver,
	worker store.NativeWorkerReservation, observer *productiveTaskObserver, assignment core.Assignment, queue string,
) {
	t.Helper()
	for {
		if _, err := observer.receive(ctx); err != nil {
			if !errors.Is(err, errProductiveNativeApproval) && !errors.Is(err, errProductiveNativeApprovalWait) {
				t.Fatal(err)
			}
			break
		}
		if observer.completed.ID != "" {
			t.Fatal("replacement successor ended before the approval boundary")
		}
	}
	if observer.started.ID == "" || observer.fileChanges != 1 {
		t.Fatal("replacement successor did not produce one exact file change")
	}
	checkProductiveWriterFile(t, observer.writerArtifact, reviewSuccessorText)
	if _, err := os.Lstat(filepath.Join(binding.Manifest.ProjectRoot, reviewSuccessorFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replacement successor changed the primary checkout")
	}
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]any{}, &inventory); err != nil || len(inventory.Assignments) != 1 || inventory.Truncated {
		t.Fatalf("replacement could not observe the successor assignment: %+v, %v", inventory, err)
	}
	row := inventory.Assignments[0]
	if row.TaskID != assignment.TaskID || row.AssignmentID != assignment.ID || row.Generation < 1 || !row.CurrentGrant || row.Enrollment != core.SessionEnrolled ||
		row.NativeSessionID != worker.NativeSessionID || row.TurnID != observer.started.ID || row.TurnStatus != "inProgress" ||
		row.WorkspaceID != worker.WorkspaceID || row.Execution != "WAITING_ON_APPROVAL" || row.NativeInteraction != "NATIVE_CLIENT_REQUIRED" ||
		row.DeliveryState != "SUBMITTED_UNKNOWN" {
		t.Fatalf("replacement did not correlate the waiting productive successor: %+v", row)
	}
	t.Logf("replacement's signed-in successor %s produced exact isolated bytes in worktree %s, turn %s and queue %s, then waited for native approval",
		worker.NativeSessionID, worker.WorkspaceID, row.TurnID, queue)
}
