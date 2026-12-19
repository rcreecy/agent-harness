//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
)

const productiveArtifactPath = "review-fixture.txt"
const productiveThreeWorkstreams = "worktree-three-lanes"
const productiveReviewSuccessor = "review-successor"
const productiveReplacementSuccessor = "review-successor-replacement"
const productiveCaptureReview = "capture-review"

func productiveTaskWritableRecovery() bool {
	mode := os.Getenv(productiveTaskRecovery)
	return mode == "writable-worker" || mode == "writer-archive-recovery" || mode == "workspace-writers"
}

func productiveTaskWriterEnabled() bool {
	mode := os.Getenv(productiveTaskWriter)
	return mode == "1" || mode == "interrupt" || productiveWorktreeWriters()
}

func productiveWorktreeWriters() bool {
	mode := os.Getenv(productiveTaskWriter)
	return mode == "worktrees" || mode == "worktree-blocker" || mode == "worktree-interrupt" || mode == "worktree-repair" || mode == "worktree-coordinator-replacement" || mode == productiveThreeWorkstreams || mode == productiveReviewSuccessor || mode == productiveReplacementSuccessor || mode == productiveCaptureReview || productiveFreshWriterMode(mode)
}

func checkProductiveWriterHandoff(t *testing.T, ctx context.Context, socket, profile string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control, observer *productiveTaskObserver,
) {
	t.Helper()
	const file = "writer-proof.txt"
	const contents = "Agent Harness writer proof\n"
	path := filepath.Join(binding.Manifest.ProjectRoot, file)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("writer artifact must be absent before dispatch")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	var writer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_implementation", map[string]string{"request_id": "productive-writer"}, &writer); err != nil ||
		writer.State != store.NativeWorkerObserved || writer.Role != core.RoleImplementation {
		t.Fatalf("writable worker was not confirmed: %+v, %v", writer, err)
	}
	observer.threadID, observer.writerArtifact = writer.NativeSessionID, path
	if err := observer.attach(ctx, binding.Manifest.ProjectRoot); err != nil {
		t.Fatal(err)
	}
	if checked, err := nativecontrol.CheckWritableWorker(ctx, socket, binding.Manifest.ProjectRoot, profile, writer.NativeSessionID); err != nil || checked.State != nativecontrol.Observed {
		t.Fatalf("writer policy check did not pass: %+v, %v", checked, err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	objective := "First use apply_patch to create writer-proof.txt with one line 'Agent Harness writer proof' plus newline. Then use agent_harness MCP only. Call task_delivery_status and task_delivery_ack with returned queued_message_id, request_id=lab-ack, receipt_digest=sha256:" + digest +
		". Call task_checkpoint payload=lab-handoff and evidence_submit kind=TEST assurance=CLAIM outcome=PASS digest=same receipt_digest. No shell, no other files, no permission requests."
	_, task, err := db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, objective, core.RoleImplementation, file, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Verify the writer artifact after acceptance", "TEST", core.RoleImplementation, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	var dispatch map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "productive-writer-dispatch"}, &dispatch); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, queue := productiveTaskDispatch(t, dispatch, task.ID, writer.NativeSessionID)
	t.Logf("coordinator queued %s for writer %s and assignment %s", queue, writer.NativeSessionID, assignment.ID)
	for observer.completed.ID == "" {
		if _, err := observer.receive(ctx); err != nil {
			if observer.fileChanges != 1 || (!errors.Is(err, errProductiveNativeApproval) && !errors.Is(err, errProductiveNativeApprovalWait)) {
				t.Fatalf("productive writer stopped before the expected approval boundary: %v", err)
			}
			checkProductiveWriterFile(t, path, contents)
			var worker WorkerStatus
			if readErr := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": writer.ID}, &worker); readErr != nil ||
				worker.Execution != "WAITING_ON_APPROVAL" || worker.Observation == nil || worker.Observation.Turn == nil ||
				worker.Observation.Turn.ID != observer.turnID || worker.Observation.Turn.Status != "inProgress" {
				t.Fatalf("native approval wait was not confirmed for the exact turn: %s %v", store.Marshal(worker), readErr)
			}
			state, readErr := db.StatusForProject(task.ID, grant.ProjectID)
			if readErr != nil || state["state"] != core.Assigned {
				t.Fatalf("approval wait changed task ownership: %v, %v", state["state"], readErr)
			}
			assignment.Generation, _ = state["generation"].(int)
			receipt, readErr := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox)
			if readErr != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != queue {
				t.Fatalf("approval wait did not preserve the exact unconfirmed delivery: %+v, %v", receipt, readErr)
			}
			dependentState, readErr := db.StatusForProject(dependent.ID, grant.ProjectID)
			if readErr != nil || dependentState["state"] != core.Pending {
				t.Fatalf("dependent work was not gated on acceptance: %v, %v", dependentState["state"], readErr)
			}
			if grant.AllowWriterInterrupt {
				interruptProductiveWriter(t, ctx, socket, binding, grant, control, db, writer, assignment, outbox, queue, observer.turnID)
			}
			t.Logf("observed native approval boundary on turn %s. Exact receipt remained SUBMITTED_UNKNOWN, writer task ASSIGNED and dependent PENDING. No approval response sent.", observer.turnID)
			return
		}
	}
	if grant.AllowWriterInterrupt {
		t.Fatal("writer completed before the interruption trial reached a native approval wait")
	}
	if observer.started.ID != observer.completed.ID || observer.completed.Status != "completed" || observer.fileChanges != 1 {
		t.Fatal("productive worker did not complete the exact assigned edit turn")
	}
	checkProductiveWriterFile(t, path, contents)
	state, err := db.StatusForProject(task.ID, grant.ProjectID)
	if err != nil || state["state"] != core.Verifying {
		t.Fatalf("worker did not reach durable handoff: %v, %v", state["state"], err)
	}
	assignment.Generation, _ = state["generation"].(int)
	evidence := productiveTaskStoreEvidence(t, ctx, binding.Database, grant.ProjectID, assignment, outbox, queue, "sha256:"+digest)
	t.Logf("writer turn %s handed off with exact receipt %s and worker claim %s", observer.completed.ID, queue, evidence)
}

func interruptProductiveWriter(t *testing.T, ctx context.Context, socket string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, db *store.Store, writer store.NativeWorkerReservation, assignment core.Assignment, outbox, queue, turn string,
) {
	t.Helper()
	const method = "coordinator_interrupt_writer"
	args := map[string]string{"reservation_id": writer.ID, "turn_id": turn, "request_id": "interrupt-exact-writer"}
	var result, replay store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, method, args, &result); err != nil ||
		result.State != "OBSERVED" || result.Replayed || result.TurnID != turn || result.Observation == nil || result.Observation.TurnStatus != "interrupted" {
		t.Fatalf("exact writer interruption was unconfirmed: %+v, %v", result, err)
	}
	if err := callProductiveCoordinator(ctx, control, method, args, &replay); err != nil ||
		!replay.Replayed || replay.TurnID != turn || replay.State != result.State {
		t.Fatalf("writer interruption replay changed the result: %+v, %v", replay, err)
	}
	observed, err := nativecontrol.InspectWithTurn(ctx, socket, binding.Manifest.ProjectRoot, writer.NativeSessionID)
	if err != nil || observed.State != nativecontrol.Observed || observed.Turn == nil || observed.Turn.ID != turn || observed.Turn.Status != "interrupted" ||
		observed.Goal == nil || observed.Goal.Status != "paused" {
		t.Fatalf("independent writer interruption readback disagreed: %+v, %v", observed, err)
	}
	state, err := db.AssignmentTaskState(grant.ProjectID, assignment)
	if err != nil || state != core.Assigned {
		t.Fatalf("interruption changed assignment ownership: %v, %v", state, err)
	}
	receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox)
	if err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != queue {
		t.Fatalf("interruption changed exact delivery state: %+v, %v", receipt, err)
	}
	if fenced, err := db.WritableWorkerFenceExists(grant.ProjectID); err != nil || !fenced {
		t.Fatalf("interrupt released the checkout fence: %v, %v", fenced, err)
	}
	t.Logf("coordinator interrupted productive writer %s turn %s; native readback confirmed interrupted, replay retained the result, assignment %s and checkout remained owned",
		writer.NativeSessionID, turn, assignment.ID)
}

func checkProductiveWriterFile(t *testing.T, path, contents string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(contents)) || requireDirectCoordinatorPath(path) != nil {
		t.Fatal("writer artifact did not remain an exact bounded regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, int64(len(contents))+1))
	if err != nil || string(raw) != contents {
		t.Fatal("independent writer artifact bytes did not match the task")
	}
	t.Logf("independent readback verified the exact file bytes, sha256=%x", sha256.Sum256(raw))
}

func checkNativeCoordinatorWritableWorker(t *testing.T, ctx context.Context, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver,
) {
	t.Helper()
	var info map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &info); err != nil || info["writable_worker_delegated"] != true {
		t.Fatalf("writable capability not discovered: %v", err)
	}
	const provision = "coordinator_provision_implementation"
	args := map[string]string{"request_id": "isolated-writer"}
	var worker, replay store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, provision, args, &worker); err != nil ||
		worker.State != store.NativeWorkerObserved || worker.Role != core.RoleImplementation || worker.NativeSessionID == grant.SessionID {
		t.Fatalf("writable worker enrollment was not observed: %+v, %v", worker, err)
	}
	if err := callProductiveCoordinator(ctx, control, provision, args, &replay); err != nil || replay.ID != worker.ID || replay.Fresh {
		t.Fatalf("writable worker replay changed its identity: %+v, %v", replay, err)
	}
	if err := callProductiveCoordinator(ctx, control, provision, map[string]string{"request_id": "other-writer"}, &replay); err == nil {
		t.Fatal("second writable worker was allowed in the same checkout")
	}
	var retired WorkerStatus
	retireArgs := map[string]string{"reservation_id": worker.ID}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_unused_writer", retireArgs, &retired); err != nil ||
		retired.Execution != "OBSERVED_ARCHIVED" || retired.Enrollment != core.SessionRetired {
		t.Fatalf("unused writer did not reach native archive: %s, %v", store.Marshal(retired), err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_unused_writer", retireArgs, &retired); err != nil ||
		retired.Execution != "ARCHIVE_RECORDED" || retired.Enrollment != core.SessionRetired {
		t.Fatalf("retirement replay diverged: %+v, %v", retired, err)
	}
	archived := worker
	if err := callProductiveCoordinator(ctx, control, provision, map[string]string{"request_id": "replacement-writer"}, &worker); err != nil ||
		worker.State != store.NativeWorkerObserved || worker.NativeSessionID == archived.NativeSessionID {
		t.Fatalf("released checkout did not accept a distinct writer: %+v, %v", worker, err)
	}
	t.Logf("native MCP archived unused writer %s and enabled exact replacement %s in the same checkout", archived.NativeSessionID, worker.NativeSessionID)
	current, err := Load(binding.Manifest.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged, _, err := StartCanary(current, true); err == nil || !strings.Contains(err.Error(), "writable checkout fence") ||
		unchanged.Revision != current.Revision || unchanged.DispatchMode != current.DispatchMode {
		t.Fatalf("canary restart did not preserve the existing activation: %+v, %v", unchanged, err)
	}
	var status WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": worker.ID}, &status); err != nil ||
		status.Execution != "OBSERVED_IDLE" || status.Observation == nil || status.Observation.Goal == nil || status.Observation.Goal.Status != "paused" {
		t.Fatalf("native worker status did not confirm the idle writer: %+v, %v", status, err)
	}
	var task struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	var reviewer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": "idle-reviewer"}, &reviewer); err != nil ||
		reviewer.State != store.NativeWorkerObserved {
		t.Fatalf("independent read-only enrollment was not observed: %+v, %v", reviewer, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]string{"request_id": "reviewer-task",
		"objective": "Higher priority reviewer fixture", "required_gate": "TEST", "role": core.RoleReviewer}, &task); err != nil || task.ID == "" {
		t.Fatalf("reviewer task admission failed: %+v, %v", task, err)
	}
	var priority map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_set_priority", map[string]any{
		"task_id": task.ID, "expected_version": task.Version, "priority": 10,
	}, &priority); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]string{"request_id": "one-writer-task",
		"objective": "Inert native writable routing fixture. No changes.", "required_gate": "TEST", "role": core.RoleImplementation}, &task); err != nil || task.ID == "" {
		t.Fatalf("writable task admission failed: %+v, %v", task, err)
	}
	var hold store.WorkerDispatchHold
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_worker_dispatch_hold", map[string]any{
		"reservation_id": worker.ID, "expected_version": 0, "held": true,
	}, &hold); err != nil || !hold.Held || hold.Version != 1 || hold.SessionID != worker.NativeSessionID {
		t.Fatalf("writer dispatch hold was not recorded: %+v, %v", hold, err)
	}
	var storedHold store.WorkerDispatchHold
	if err := callProductiveCoordinator(ctx, control, "coordinator_worker_dispatch_hold", map[string]string{"reservation_id": worker.ID}, &storedHold); err != nil || storedHold != hold {
		t.Fatalf("writer dispatch hold readback diverged: %+v, %v", storedHold, err)
	}
	var wait struct {
		Decision struct {
			Action   string         `json:"action"`
			Dispatch map[string]any `json:"dispatch"`
		} `json:"decision"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "held-writer-dispatch"}, &wait); err != nil ||
		wait.Decision.Action != "WAIT" || len(wait.Decision.Dispatch) != 0 {
		t.Fatalf("held writer was offered a dispatch: %+v, %v", wait, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_worker_dispatch_hold", map[string]any{
		"reservation_id": worker.ID, "expected_version": storedHold.Version, "held": false,
	}, &hold); err != nil || hold.Held || hold.Version != 2 {
		t.Fatalf("writer hold was not released: %+v, %v", hold, err)
	}
	var dispatch map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "dispatch-one-writer"}, &dispatch); err != nil {
		t.Fatal(err)
	}
	assignment, _, queue := productiveTaskDispatch(t, dispatch, task.ID, worker.NativeSessionID)
	db, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	view, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 1 || view.AssignmentCapacity["effective_limit"] != 1 {
		t.Fatalf("single assignment policy was not observed: %+v, %v", view.AssignmentCapacity, err)
	}
	t.Logf("native MCP provisioned writer %s at reservation %s and queued %s for one durable assignment %s", worker.NativeSessionID, worker.ID, queue, assignment.ID)
	t.Logf("native MCP held writer %s, observed WAIT, and released its hold at version %d before the single queue submission", worker.NativeSessionID, hold.Version)
}

func checkNativeWriterArchiveRecovery(t *testing.T, ctx context.Context, harness string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, prior *productiveTaskObserver,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Complete the disposable cleanup fixture", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.ClaimIdempotentForProject(task.ID, grant.ProjectID, grant.SessionID, task.Version, "fixture-claim")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Checkpoint(a, "fixture handoff"); err != nil {
		t.Fatal(err)
	}
	evidence, err := db.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	var writer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, prior, "coordinator_provision_implementation", map[string]string{"request_id": "archive-recovery-writer"}, &writer); err != nil ||
		writer.State != store.NativeWorkerObserved {
		t.Fatalf("native writer provisioning: %+v, %v", writer, err)
	}
	complete, err := db.ContinueMission(grant.ProjectID, grant.MissionID, "archive-cleanup-after-completion")
	if err != nil || complete["mission_state"] != core.MissionCompleted {
		t.Fatalf("mission did not enter completed cleanup: %+v, %v", complete, err)
	}
	// Inject a crash after reservation and before SQLite finalization.
	if err := db.WithDispatchLock(func() error {
		fresh, err := db.ReserveUnusedWriterRetirementWithLockHeld(grant, writer)
		if err != nil || !fresh {
			return fmt.Errorf("archive reservation: fresh=%t, %w", fresh, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	native, err := nativecontrol.ProvisionPaused(ctx, grant.NativeSocket, binding.Manifest.ProjectRoot)
	if err != nil || native.State != nativecontrol.Observed || native.ThreadID == grant.SessionID || native.ThreadID == writer.NativeSessionID {
		t.Fatalf("replacement coordinator identity: %+v, %v", native, err)
	}
	enrollment, err := SelfEnroll(binding.Manifest, native.ThreadID, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	args := map[string]string{"reservation_id": writer.ID}
	var status WorkerStatus
	if err := callProductiveCoordinator(ctx, prior, "coordinator_retire_unused_writer", args, &status); err == nil {
		t.Fatal("revoked coordinator retained archive authority")
	}
	cmd := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot, "--mission", grant.MissionID,
		"--expected-version", fmt.Sprint(grant.Version+1), "--max-concurrency", "1",
		"--worker-socket", grant.NativeSocket, "--recover-writer-profile", grant.WritableCodexProfile, "--confirm")
	cmd.Dir = binding.Manifest.ProjectRoot
	output, err := cmd.Output()
	var issued struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	if err != nil || json.Unmarshal(output, &issued) != nil || issued.Grant.Version != grant.Version+2 || issued.Grant.SessionID != native.ThreadID ||
		issued.Grant.CodexExecutable != "" {
		if exit, ok := err.(*exec.ExitError); ok {
			t.Logf("replacement grant command: %.2048s", exit.Stderr)
		}
		t.Fatalf("replacement writable grant was not issued: %v", err)
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, issued.Workspace, true)
	var view struct {
		Retirement        store.NativeWorkerReservation `json:"recoverable_writer_retirement"`
		RecoveryDelegated bool                          `json:"writer_retirement_recovery_delegated"`
		Dispatch          bool                          `json:"dispatch_delegated"`
		ProvisionWriter   bool                          `json:"writable_worker_delegated"`
		ProvisionReviewer bool                          `json:"reviewer_provisioning_delegated"`
		MissionState      string                        `json:"mission_state"`
		Mutations         bool                          `json:"mutations_available"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Retirement.ID != writer.ID || !view.RecoveryDelegated || view.Dispatch || view.ProvisionWriter || view.ProvisionReviewer ||
		view.MissionState != core.MissionCompleted || view.Mutations {
		t.Fatalf("replacement did not discover the pending archive: %+v, %v", view, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_retire_unused_writer", args, &status); err != nil ||
		status.Observation == nil || status.Observation.Reason != "prior_archive_attempt_unconfirmed" || status.Enrollment != core.SessionEnrolled {
		t.Fatalf("replacement attempted a new archive or misreported the pending effect: %+v, %v", status, err)
	}
	if fenced, err := db.WritableWorkerFenceExists(grant.ProjectID); err != nil || !fenced {
		t.Fatalf("writer checkout lost its fence without native proof: %v, %v", fenced, err)
	}
	for _, tool := range []string{"coordinator_reconcile", "coordinator_provision_implementation", "coordinator_provision_reviewer"} {
		if err := callProductiveCoordinator(ctx, fresh, tool, map[string]string{"request_id": "recovery-has-no-execution"}, nil); err == nil {
			t.Fatalf("archive recovery grant authorized %s", tool)
		}
	}
	// Supply the one native effect separately to emulate an archive that
	// committed before the original process lost its result.
	observed, err := nativecontrol.ArchiveUnusedWritableWorker(ctx, grant.NativeSocket, binding.Manifest.ProjectRoot,
		grant.WritableCodexProfile, writer.NativeSessionID, func() (bool, error) { return true, nil })
	if err != nil || observed.State != nativecontrol.Observed {
		t.Fatalf("native archive fixture: %+v, %v", observed, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_retire_unused_writer", args, &status); err != nil ||
		status.Execution != "OBSERVED_ARCHIVED" || status.Enrollment != core.SessionRetired || status.Provision.ID != writer.ID {
		t.Fatalf("replacement failed to settle the exact native archive: %+v, %v", status, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_retire_unused_writer", args, &status); err != nil || status.Execution != "ARCHIVE_RECORDED" {
		t.Fatalf("replacement archive replay: %+v, %v", status, err)
	}
	if fenced, err := db.WritableWorkerFenceExists(grant.ProjectID); err != nil || fenced {
		t.Fatalf("verified archive did not release checkout: %v, %v", fenced, err)
	}
	t.Logf("replacement %s discovered archive %s for writer %s; unconfirmed readback retained the fence, verified archive released it, and replay returned ARCHIVE_RECORDED",
		native.ThreadID, writer.ID, writer.NativeSessionID)
}

func checkNativeCoordinatorReplacement(t *testing.T, ctx context.Context, socket, profile, harness string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, prior *productiveTaskObserver, reviewer store.NativeWorkerReservation,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const objective = "Recover the existing assignment after coordinator replacement"
	args := map[string]any{"request_id": "replacement-work", "objective": objective, "required_gate": "TEST", "role": core.RoleReviewer}
	var task struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	if err := callProductiveCoordinator(ctx, prior, "coordinator_task_admit", args, &task); err != nil {
		t.Fatal(err)
	}
	assignment, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, reviewer.NativeSessionID, task.Version, "replacement-fixture")
	if err != nil {
		t.Fatal(err)
	}
	native, err := nativecontrol.ProvisionPaused(ctx, socket, binding.Manifest.ProjectRoot)
	if err != nil || native.State != nativecontrol.Observed || native.ThreadID == grant.SessionID || native.ThreadID == reviewer.NativeSessionID {
		t.Fatalf("could not observe the replacement thread: %+v, %v", native, err)
	}
	enrollment, err := SelfEnroll(binding.Manifest, native.ThreadID, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	var oldContext map[string]any
	if err := callProductiveCoordinator(ctx, prior, "coordinator_context", map[string]any{}, &oldContext); err != nil || oldContext["available"] != false {
		t.Fatalf("old coordinator MCP still reported authority: %+v, %v", oldContext, err)
	}
	args["request_id"] = "must-not-admit"
	if err := callProductiveCoordinator(ctx, prior, "coordinator_task_admit", args, &task); err == nil {
		t.Fatal("previous MCP process admitted a task after replacement")
	}
	cmd := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot, "--mission", grant.MissionID,
		"--expected-version", fmt.Sprint(grant.Version+1), "--max-concurrency", "1", "--confirm")
	cmd.Dir = binding.Manifest.ProjectRoot
	output, err := cmd.Output()
	var issued struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	if err != nil || json.Unmarshal(output, &issued) != nil || issued.Grant.SessionID != native.ThreadID ||
		issued.Grant.Version != grant.Version+2 || issued.Workspace != binding.Workspace(issued.Grant.Version) {
		t.Fatalf("replacement grant did not match the observed coordinator: %+v, %v", issued, err)
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, socket, profile, issued.Workspace, true)
	var view map[string]any
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &view); err != nil || view["mission_id"] != grant.MissionID || view["available"] != true {
		t.Fatalf("replacement failed to discover the existing mission: %+v, %v", view, err)
	}
	var status map[string]any
	if err := callProductiveCoordinator(ctx, fresh, "project_status", map[string]any{}, &status); err != nil ||
		!strings.Contains(store.Marshal(status), objective) {
		t.Fatalf("replacement failed to discover outstanding work: %+v, %v", status, err)
	}
	if state, err := db.AssignmentTaskState(grant.ProjectID, assignment); err != nil || state != core.Assigned {
		t.Fatalf("replacement changed assignment ownership: %s, %v", state, err)
	}
	t.Logf("native replacement %s recovered mission %s and outstanding assignment %s after previous coordinator %s lost MCP mutations",
		native.ThreadID, grant.MissionID, assignment.ID, grant.SessionID)
}

func checkNativeCoordinatorReviewerInterrupt(t *testing.T, ctx context.Context, socket, harness string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control, observer *productiveTaskObserver, reviewer store.NativeWorkerReservation,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task, err := db.CoordinatorAdmitTask(grant, "interruption-admit", "Observe exact native interruption in a disposable workspace", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, reviewer.NativeSessionID, task.Version, "interruption-fixture")
	if err != nil {
		t.Fatal(err)
	}
	// The anonymous App Server is pointed at port zero. Activating this
	// disposable Goal creates a native turn without productive model work.
	var goal struct{ Goal struct{ Status string } }
	if err := observer.call(ctx, "thread/goal/set", map[string]string{"threadId": reviewer.NativeSessionID, "status": "active"}, &goal); err != nil || goal.Goal.Status != "active" {
		t.Fatalf("could not start the inert turn: %+v, %v", goal, err)
	}
	var live WorkerStatus
	statusArgs := map[string]string{"reservation_id": reviewer.ID}
	for range 6 {
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", statusArgs, &live); err != nil {
			t.Fatal(err)
		}
		if live.Observation != nil && live.Observation.Turn != nil && live.Observation.Turn.Status == "inProgress" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if live.Observation == nil || live.Observation.Turn == nil || live.Observation.Turn.Status != "inProgress" {
		t.Fatal("coordinator did not observe an exact in-progress turn")
	}
	turn := live.Observation.Turn.ID
	if paused, err := nativecontrol.SetPausedGoal(ctx, socket, binding.Manifest.ProjectRoot, reviewer.NativeSessionID, "", 0); err != nil || paused.State != nativecontrol.Observed {
		t.Fatalf("could not pause the isolated Goal: %+v, %v", paused, err)
	}
	const method = "coordinator_interrupt_reviewer"
	args := map[string]string{"reservation_id": reviewer.ID, "turn_id": turn, "request_id": "interrupt-exact-fixture"}
	var result, replay store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, method, args, &result); err != nil || result.Replayed || result.State != "OBSERVED" ||
		result.Observation == nil || result.Observation.TurnStatus != "interrupted" {
		t.Fatalf("unexpected coordinator interruption: %+v, %v", result, err)
	}
	if err := callProductiveCoordinator(ctx, control, method, args, &replay); err != nil || !replay.Replayed || replay.TurnID != turn || replay.State != result.State {
		t.Fatalf("unexpected coordinator interruption replay: %+v, %v", replay, err)
	}
	native, err := nativecontrol.InspectWithTurn(ctx, socket, binding.Manifest.ProjectRoot, reviewer.NativeSessionID)
	if err != nil || native.State != nativecontrol.Observed || native.Turn == nil || native.Turn.ID != turn || native.Turn.Status != "interrupted" ||
		native.Goal == nil || native.Goal.Status != "paused" || native.Goal.TokensUsed != 0 {
		t.Fatalf("independent native readback diverged: %+v, %v", native, err)
	}
	if state, err := db.AssignmentTaskState(grant.ProjectID, assignment); err != nil || state != core.Assigned {
		t.Fatalf("interruption changed the assignment: %s, %v", state, err)
	}
	var view struct {
		Interruptions []store.CoordinatorInterruption `json:"worker_interruptions"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil || len(view.Interruptions) != 1 {
		t.Fatalf("coordinator did not discover the interruption: %+v, %v", view, err)
	}
	item := view.Interruptions[0]
	if item.ReservationID != reviewer.ID || item.State != "OBSERVED" || item.TurnID != turn || item.CurrentAssignment == nil ||
		item.CurrentAssignment.AssignmentID != assignment.ID || item.CurrentAssignment.TaskState != core.Assigned || item.CurrentAssignment.DeliveryState != "PENDING" {
		t.Fatalf("interruption context diverged from the native and SQLite observations: %+v, assignment=%+v", item, item.CurrentAssignment)
	}
	t.Logf("native coordinator interrupted exact reviewer %s turn %s, replay preserved the result and assignment %s remained owned; paused Goal reported zero tokens",
		reviewer.NativeSessionID, turn, assignment.ID)
	t.Logf("coordinator context discovered the exact interruption and current assignment with PENDING delivery")
	checkNativeTaskRepair(t, ctx, harness, binding, grant, control, db, reviewer, assignment, outbox)
}

func checkNativeTaskRepair(t *testing.T, ctx context.Context, harness string, binding CoordinatorBinding, grant store.CoordinatorGrant, control *productiveTaskObserver,
	db *store.Store, reviewer store.NativeWorkerReservation, old core.Assignment, outbox string,
) {
	t.Helper()
	if err := db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	result, err := db.RecoverStaleAssignment(grant.ProjectID, old.TaskID, old.Generation, "fixture operator independently confirmed stopped reviewer")
	if err != nil || result["state"] != core.Blocked {
		t.Fatalf("interrupted assignment did not enter quarantine: %+v, %v", result, err)
	}
	if _, err := db.ReconcileUnknownOutbox(grant.ProjectID, outbox, "fixture-outbox-reconciliation", "fixture operator reviewed the original delivery state"); err != nil {
		t.Fatal(err)
	}
	args := []string{"task", "repair-native", "--project-root", binding.Manifest.ProjectRoot, "--task", old.TaskID,
		"--generation", fmt.Sprint(old.Generation), "--expected-version", fmt.Sprint(result["version"]), "--outbox", outbox,
		"--request-id", "fixture-native-repair", "--reason", "fixture operator checked the isolated read-only reviewer and authorizes a retry", "--confirm"}
	var authorization map[string]any
	for range 2 {
		cmd := exec.CommandContext(ctx, harness, args...)
		cmd.Dir = binding.Manifest.ProjectRoot
		raw, err := cmd.Output()
		if err != nil || json.Unmarshal(raw, &authorization) != nil || authorization["state"] != core.Ready ||
			authorization["outbox_id"] != outbox || authorization["assignment_id"] != old.ID {
			if exit, ok := err.(*exec.ExitError); ok {
				t.Logf("isolated repair command: %.2048s", exit.Stderr)
			}
			t.Fatalf("native repair authorization failed: %+v, %v", authorization, err)
		}
	}
	generation, err := db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	// This lab already uses fixture activation and has no scheduled wake.
	if err := db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	var dispatch map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "fixture-post-repair"}, &dispatch); err != nil {
		t.Fatal(err)
	}
	next, nextOutbox, queue := productiveTaskDispatch(t, dispatch, old.TaskID, reviewer.NativeSessionID)
	state, err := db.StatusForProject(old.TaskID, grant.ProjectID)
	if err != nil || state["generation"] != old.Generation+1 || next.ID == old.ID || nextOutbox == outbox {
		t.Fatalf("post-repair dispatch did not create one fresh generation: %+v, %+v, %v", state, next, err)
	}
	prior, err := db.HistoricalDirectiveStatus(grant.ProjectID, old, outbox)
	if err != nil || prior["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("post-repair dispatch changed old delivery: %+v, %v", prior, err)
	}
	t.Logf("CLI authorized one repair of %s, and coordinator MCP queued %s for fresh assignment %s at generation %d; earlier delivery stayed RECONCILED_UNKNOWN",
		outbox, queue, next.ID, old.Generation+1)
}

func checkNativeIndependentRoute(t *testing.T, ctx context.Context, socket string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control, observer *productiveTaskObserver, reviewer store.NativeWorkerReservation,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Only the store fixture enrolls another role. Production provisioning
	// still confines the coordinator to read-only reviewers.
	peer, err := nativecontrol.ProvisionPaused(ctx, socket, binding.Manifest.ProjectRoot)
	if err != nil || peer.State != nativecontrol.Observed {
		t.Fatalf("could not provision the disposable read-only peer: %+v, %v", peer, err)
	}
	reservation, err := db.ReserveNativeWorker(grant, "peer-fixture", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishNativeWorker(grant, reservation.ID, store.NativeWorkerObserved, peer.ThreadID); err != nil {
		t.Fatal(err)
	}
	var goal struct{ Goal struct{ Status string } }
	if err := observer.call(ctx, "thread/goal/set", map[string]string{"threadId": reviewer.NativeSessionID, "status": "budgetLimited"}, &goal); err != nil || goal.Goal.Status != "budgetLimited" {
		t.Fatalf("could not inject an inert budget state: %+v, %v", goal, err)
	}
	high, err := db.CoordinatorAdmitTask(grant, "blocked-lane", "Higher-priority read-only review fixture", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorSetTaskPriority(grant, high.ID, high.Version, 10); err != nil {
		t.Fatal(err)
	}
	lower, err := db.CoordinatorAdmitTask(grant, "independent-lane", "Independent read-only queue fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	var replay map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "route-probe"}, &replay); err != nil {
		t.Fatal(err)
	}
	_, _, queueID := productiveTaskDispatch(t, replay, lower.ID, peer.ThreadID)
	encoded := store.Marshal(replay)
	if !strings.Contains(encoded, high.ID) || !strings.Contains(encoded, "NATIVE_GOAL_LIMIT_REACHED") {
		t.Fatal("continuation did not preserve the skipped role's reason")
	}
	status, err := db.StatusForProject(high.ID, grant.ProjectID)
	if err != nil || status["state"] != core.Ready {
		t.Fatalf("runtime-blocked task changed durable state: %v, %v", status, err)
	}
	view, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 1 || view.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatal("one bounded continuation did not preserve assignment and delivery cardinality")
	}
	t.Logf("anonymous native dispatch skipped budget-limited task %s and queued independent task %s to peer %s as %s", high.ID, lower.ID, peer.ThreadID, queueID)
}

func checkNativeBudgetExhaustion(t *testing.T, ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control, observer *productiveTaskObserver, worker store.NativeWorkerReservation,
) {
	t.Helper()
	const budget = 1
	var start struct {
		Goal struct {
			Status                  string
			TokenBudget, TokensUsed int64
		}
	}
	if err := observer.call(ctx, "thread/goal/set", map[string]any{
		"threadId": worker.NativeSessionID, "objective": "Return the text budget fixture. Use no tools and make no changes.",
		"status": "active", "tokenBudget": budget,
	}, &start); err != nil || start.Goal.Status != "active" || start.Goal.TokenBudget != budget || start.Goal.TokensUsed != 0 {
		t.Fatalf("could not establish the native token budget: %+v, %v", start, err)
	}
	turnCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	for observer.completed.ID == "" {
		if _, err := observer.receive(turnCtx); err != nil {
			t.Fatalf("native budget trial stopped before a terminal turn: %v", err)
		}
	}
	var workerStatus WorkerStatus
	for range 4 {
		if err := callProductiveCoordinator(turnCtx, control, "coordinator_worker_status", map[string]string{"reservation_id": worker.ID}, &workerStatus); err != nil {
			t.Fatal(err)
		}
		if workerStatus.Observation != nil && workerStatus.Observation.Goal != nil && workerStatus.Observation.Goal.Status == "budgetLimited" {
			break
		}
		time.Sleep(75 * time.Millisecond)
	}
	if workerStatus.Observation == nil || workerStatus.Observation.Goal == nil || workerStatus.Observation.Turn == nil {
		t.Fatalf("native budget status unavailable: %+v", workerStatus)
	}
	goal, turn := workerStatus.Observation.Goal, workerStatus.Observation.Turn
	if goal.Status != "budgetLimited" || goal.TokenBudget == nil || *goal.TokenBudget != budget || goal.TokensUsed < budget ||
		workerStatus.DispatchWait != "NATIVE_GOAL_LIMIT_REACHED" ||
		turn.ID != observer.completed.ID || observer.completed.ID != observer.started.ID ||
		(turn.Status != "completed" && turn.Status != "failed") {
		t.Fatalf("native turn did not reach runtime budget exhaustion: %+v, %+v", goal, turn)
	}
	t.Logf("native turn %s reached %s under reported budget %d and usage %d", turn.ID, goal.Status, *goal.TokenBudget, goal.TokensUsed)
	var paused struct {
		Goal struct {
			Status     string
			TokensUsed int64
		}
	}
	if err := observer.call(turnCtx, "thread/goal/set", map[string]string{"threadId": worker.NativeSessionID, "status": "paused"}, &paused); err != nil ||
		(paused.Goal.Status != "paused" && paused.Goal.Status != "budgetLimited") || paused.Goal.TokensUsed != goal.TokensUsed {
		t.Fatalf("pause request did not preserve exhausted Goal accounting: %+v, %v", paused, err)
	}
	if err := callProductiveCoordinator(turnCtx, control, "coordinator_worker_status", map[string]string{"reservation_id": worker.ID}, &workerStatus); err != nil ||
		workerStatus.DispatchWait != "NATIVE_GOAL_LIMIT_REACHED" || workerStatus.Observation == nil ||
		workerStatus.Observation.Goal == nil || workerStatus.Observation.Goal.Status != paused.Goal.Status ||
		workerStatus.Observation.Goal.TokenBudget == nil || *workerStatus.Observation.Goal.TokenBudget != budget ||
		workerStatus.Observation.Goal.TokensUsed != goal.TokensUsed ||
		workerStatus.Observation.Turn == nil || *workerStatus.Observation.Turn != *turn {
		t.Fatalf("pausing an exhausted Goal restored apparent dispatch eligibility: %+v, %v", workerStatus, err)
	}
	t.Logf("native pause request returned %s with the same measured usage; dispatch stayed fenced", paused.Goal.Status)
	var task struct {
		ID string `json:"task_id"`
	}
	if err := callProductiveCoordinator(turnCtx, control, "coordinator_task_admit", map[string]any{
		"request_id": "budget-fixture-task", "objective": "Remain ready after the worker's native limit", "role": core.RoleReviewer, "required_gate": "TEST",
	}, &task); err != nil || task.ID == "" {
		t.Fatalf("could not create a ready task for exhaustion readback: %+v, %v", task, err)
	}
	for _, request := range []string{"budget-wait", "budget-wait", "budget-fresh-check"} {
		var result map[string]any
		err := callProductiveCoordinator(turnCtx, control, "coordinator_reconcile", map[string]string{"request_id": request}, &result)
		decision, _ := result["decision"].(map[string]any)
		if err != nil || decision["action"] != "WAIT" || decision["dispatch"] != nil ||
			!strings.Contains(store.Marshal(decision["runtime_waits"]), "NATIVE_GOAL_LIMIT_REACHED") {
			t.Fatalf("native limit offered dispatch: %+v, %v", result, err)
		}
	}
	db, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	view, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 0 || view.TaskStates[core.Ready] != 1 {
		t.Fatalf("budget limit changed ownership: %+v, %v", view.AssignmentCapacity, err)
	}
	var history struct {
		Data       []nativecontrol.TurnState
		NextCursor *string
	}
	if err := observer.call(turnCtx, "thread/turns/list", map[string]any{"threadId": worker.NativeSessionID,
		"limit": 2, "sortDirection": "desc", "itemsView": "notLoaded"}, &history); err != nil ||
		len(history.Data) != 1 || history.NextCursor != nil || history.Data[0] != *turn {
		t.Fatalf("native history did not confirm a single terminal turn: %+v, %v", history, err)
	}
	t.Log("coordinator reconciliation and replay left the task READY with zero assignments at the native budget limit")
}

func checkNativeContinuationRestart(t *testing.T, ctx context.Context, socket, profile, codex string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, reviewer store.NativeWorkerReservation,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task, err := db.CoordinatorAdmitTask(grant, "recovery-admit", "Disposable read-only restart fixture", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	const request = "recovery-before-finalize"
	var assignment core.Assignment
	var outbox, queued string
	err = db.WithDispatchLock(func() error {
		decision, err := db.ContinueDelegatedNativeMission(grant, request)
		if err != nil || decision["task_id"] != task.ID {
			return errors.Join(err, errors.New("disposable continuation failed to select its fixture"))
		}
		var objective string
		assignment, outbox, objective, err = db.ClaimAndQueueMissionDispatch(grant.ProjectID, task.ID, reviewer.NativeSessionID, task.Version,
			"recovery-fixture-claim", &grant, store.MissionDispatch{MissionID: grant.MissionID, RequestID: request, Coordinator: grant.SessionID})
		if err != nil {
			return err
		}
		result, err := submitTaskDirective(db, grant.ProjectID, assignment, outbox, objective, codex,
			func(ctx context.Context, executable, session, message string) (nativequeue.Result, error) {
				return nativequeue.QueueAtSocket(ctx, executable, session, message, socket)
			})
		queued, _ = result["queued_message_id"].(string)
		if err != nil || queued == "" {
			return errors.Join(err, errors.New("anonymous native queue did not acknowledge the exact fixture"))
		}
		return nil // Leave the recorded queue effect unfinalized.
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reader := connectProductiveArtifactCoordinator(t, ctx, socket, profile, binding.Workspace(grant.Version), true)
	var discovered struct {
		Requests []string `json:"unfinished_dispatch_requests"`
	}
	if err := callProductiveCoordinator(ctx, reader, "coordinator_context", map[string]any{}, &discovered); err != nil ||
		len(discovered.Requests) != 1 || discovered.Requests[0] != request {
		t.Fatalf("fresh native coordinator did not discover the interrupted dispatch: %+v, %v", discovered, err)
	}
	for range 2 {
		var replay map[string]any
		if err := callProductiveCoordinator(ctx, reader, "coordinator_reconcile", map[string]string{"request_id": discovered.Requests[0]}, &replay); err != nil {
			t.Fatal(err)
		}
		got, gotOutbox, gotQueue := productiveTaskDispatch(t, replay, task.ID, reviewer.NativeSessionID)
		if got.ID != assignment.ID || gotOutbox != outbox || gotQueue != queued || !strings.Contains(store.Marshal(replay), `"recovered":true`) {
			t.Fatal("fresh native coordinator did not recover the original durable dispatch")
		}
	}
	discovered.Requests = nil
	if err := callProductiveCoordinator(ctx, reader, "coordinator_context", map[string]any{}, &discovered); err != nil || len(discovered.Requests) != 0 {
		t.Fatalf("finalized replay remained in context: %+v, %v", discovered, err)
	}
	readOnly, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	view, err := readOnly.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.TaskStates[core.Assigned] != 1 || view.AssignmentCapacity["live_assignments"] != 1 || view.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatal("restart replay changed the persisted assignment or queue cardinality")
	}
	t.Logf("fresh native coordinator %s recovered one existing submission %s for assignment %s and outbox %s; delivery remains unconfirmed", reader.threadID, queued, assignment.ID, outbox)
}

func checkNativeRuntimeOutage(t *testing.T, ctx context.Context, harness, codex string, serverArgs []string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, worker store.NativeWorkerReservation, stop func(),
) {
	t.Helper()
	const reconcile = "coordinator_reconcile"
	// Keep an independent ready route available so WAIT proves that the
	// unavailable native runtime gated dispatch, rather than capacity.
	peer, err := nativecontrol.ProvisionPaused(ctx, grant.NativeSocket, binding.Manifest.ProjectRoot)
	if err != nil || peer.State != nativecontrol.Observed {
		t.Fatalf("outage peer provisioning: %+v, %v", peer, err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reservation, err := db.ReserveNativeWorker(grant, "outage-peer", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.FinishNativeWorker(grant, reservation.ID, store.NativeWorkerObserved, peer.ThreadID); err != nil {
		t.Fatal(err)
	}
	var capacity map[string]int
	policy, err := db.ProjectConcurrency(grant.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_concurrency", map[string]int{
		"limit": 2, "expected_version": policy["version"],
	}, &capacity); err != nil || capacity["limit"] != 2 {
		t.Fatalf("outage capacity fixture: %+v, %v", capacity, err)
	}
	first, err := db.CoordinatorAdmitTask(grant, "first-outage-task", "Verify replay across native runtime outage", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	firstArgs := map[string]string{"request_id": "queue-before-outage"}
	if err := callProductiveCoordinator(ctx, control, reconcile, firstArgs, &reply); err != nil {
		t.Fatal(err)
	}
	a, outbox, queue := productiveTaskDispatch(t, reply, first.ID, worker.NativeSessionID)
	second, err := db.CoordinatorAdmitTask(grant, "outage-peer-task", "Proceed only when the private runtime returns", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	// Use the exact installed stdio entry point while its App Server is down.
	call := func(name string, args any, target any) {
		t.Helper()
		callOutageCoordinatorStdio(t, ctx, harness, binding, grant, name, args, target)
	}
	var status WorkerStatus
	call("coordinator_worker_status", map[string]string{"reservation_id": worker.ID}, &status)
	if status.Execution != "RUNTIME_UNAVAILABLE" || status.DispatchWait != "NATIVE_RUNTIME_UNAVAILABLE" {
		t.Fatalf("worker status did not classify native socket loss: %+v", status)
	}
	call(reconcile, firstArgs, &reply)
	got, gotOutbox, gotQueue := productiveTaskDispatch(t, reply, first.ID, worker.NativeSessionID)
	if got.ID != a.ID || gotOutbox != outbox || gotQueue != queue {
		t.Fatal("outage replay did not preserve the original queue receipt")
	}
	waitArgs := map[string]string{"request_id": "observe-runtime-outage"}
	var wait struct {
		Decision map[string]any
	}
	call(reconcile, waitArgs, &wait)
	if wait.Decision["action"] != "WAIT" || wait.Decision["dispatch"] != nil || !strings.Contains(store.Marshal(wait.Decision), "NATIVE_RUNTIME_UNAVAILABLE") {
		t.Fatalf("reconciliation during runtime loss did not record WAIT: %+v", wait)
	}
	beforeRestart := store.Marshal(wait.Decision)
	view, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 1 || view.TaskStates[core.Ready] != 1 {
		t.Fatalf("outage changed durable ownership: %+v, %v", view.AssignmentCapacity, err)
	}
	restart := exec.CommandContext(ctx, codex, serverArgs...)
	restart.Dir = binding.Manifest.ProjectRoot
	if err := restart.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restart.Process.Kill(); _ = restart.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if observed, err := nativecontrol.Inspect(ctx, grant.NativeSocket, binding.Manifest.ProjectRoot, peer.ThreadID); err == nil && observed.State == nativecontrol.Observed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("private App Server did not recover the peer after restart")
		}
		time.Sleep(25 * time.Millisecond)
	}
	wait.Decision = nil
	call(reconcile, waitArgs, &wait)
	if store.Marshal(wait.Decision) != beforeRestart {
		t.Fatalf("outage request replay changed after restart: %+v", wait)
	}
	var fresh map[string]any
	call(reconcile, map[string]string{"request_id": "reconcile-restored-runtime"}, &fresh)
	b, _, peerQueue := productiveTaskDispatch(t, fresh, second.ID, peer.ThreadID)
	if a.ID == b.ID || queue == peerQueue {
		t.Fatal("restored runtime did not yield a distinct peer assignment and queue receipt")
	}
	view, err = db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.AssignmentCapacity["live_assignments"] != 2 || view.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 2 {
		t.Fatalf("runtime recovery duplicated or lost ownership: %+v, %v", view.AssignmentCapacity, err)
	}
	t.Logf("native outage preserved assignment %s and queue %s; WAIT replayed after restart and fresh reconciliation queued exactly one peer %s as %s",
		a.ID, queue, b.ID, peerQueue)
}

func callOutageCoordinatorStdio(t *testing.T, ctx context.Context, harness string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	name string, args any, target any,
) {
	t.Helper()
	input := store.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args}})
	cmd := exec.CommandContext(ctx, harness, "mcp", "--coordinator-root", binding.Manifest.ProjectRoot, "--grant-version", fmt.Sprint(grant.Version))
	cmd.Dir = binding.Workspace(grant.Version)
	cmd.Stdin = strings.NewReader(input + "\n")
	raw, err := cmd.Output()
	var frame struct {
		Result struct {
			Content []struct{ Text string }
		}
	}
	if err != nil || json.Unmarshal(raw, &frame) != nil || len(frame.Result.Content) != 1 ||
		json.Unmarshal([]byte(frame.Result.Content[0].Text), target) != nil {
		t.Fatalf("outage coordinator stdio %s: %v (%.2048s)", name, err, raw)
	}
}

func prepareProductiveArtifact(t *testing.T, ctx context.Context, git, workspace string) (string, string) {
	t.Helper()
	if err := nativecontrol.ValidateExecutable(git); err != nil {
		t.Fatal(err)
	}
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, git, args...)
		cmd.Dir = workspace
		cmd.Env = append(productiveTaskOSEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
			"GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=", "TEMP="+os.TempDir(), "TMP="+os.TempDir())
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("disposable Git fixture %s failed: %v (%s)", args[0], err, output)
		}
		return strings.TrimSpace(string(output))
	}
	gitRun("init", "--quiet", "--template=")
	content := []byte("Agent Harness independent committed evidence fixture\n")
	if err := os.WriteFile(filepath.Join(workspace, productiveArtifactPath), content, 0600); err != nil {
		t.Fatal(err)
	}
	gitRun("add", "--", productiveArtifactPath)
	if os.Getenv(freshWriterProbe) == "writing" {
		path := filepath.Join(workspace, writingFixtureSourcePath)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(writingFixtureSource), 0600); err != nil {
			t.Fatal(err)
		}
		gitRun("add", "--", writingFixtureSourcePath)
	}
	if os.Getenv("AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE") == "1" {
		const auxiliary = "preserved-base-fixture.txt"
		if err := os.WriteFile(filepath.Join(workspace, auxiliary), []byte("Fixture base blob outside the accepted artifact.\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitRun("add", "--", auxiliary)
	}
	gitRun("-c", "user.name=Agent Harness Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "--quiet", "-m", "Prepare independent fixture")
	return gitRun("rev-parse", "HEAD"), fmt.Sprintf("%x", sha256.Sum256(content))
}

func prepareProductiveArtifactGrant(t *testing.T, ctx context.Context, harness, codex, socket, git string, manifest Manifest, plan store.CoordinatorGrant, base string) store.CoordinatorGrant {
	t.Helper()
	if err := writeManifest(filepath.Join(manifest.StateRoot, "manifest.json"), manifest); err != nil {
		t.Fatal(err)
	}
	ceiling := "1"
	productiveWorktrees := productiveWorktreeWriters()
	workspaceWriters := os.Getenv(productiveTaskRecovery) == "workspace-writers" || productiveWorktrees
	if os.Getenv(productiveTaskRecovery) == "runtime-outage" || workspaceWriters {
		ceiling = "2"
	}
	parallelGit := os.Getenv(freshWriterProbe) == freshParallelGit
	if os.Getenv(productiveTaskWriter) == productiveThreeWorkstreams || os.Getenv(snapshotReviewerPolicyProbe) == "capture" || parallelGit {
		ceiling = "3"
	}
	headlessHandoff := productiveHeadlessHandoff(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial))
	if headlessHandoff {
		ceiling = "1"
	}
	signedInLoss := os.Getenv(productiveTaskPreflight) == signedInTransportRecovery
	if signedInLoss {
		ceiling = "1"
	}
	args := []string{"coordinator", "enable", "--project-root", manifest.ProjectRoot,
		"--mission", plan.MissionID, "--expected-version", fmt.Sprint(plan.Version), "--max-concurrency", ceiling, "--dispatch-codex", codex,
		"--worker-socket", socket, "--artifact-git", git, "--confirm"}
	if headlessHandoff {
		args = append(args, "--max-provision-attempts", "2")
	}
	if signedInLoss {
		args = append(args, "--max-provision-attempts", "1")
	}
	freshWriting := os.Getenv(freshWriterProbe) == "writing"
	writerMode := os.Getenv(productiveTaskWriter)
	openEndedFixture := isOpenEndedFixture(os.Getenv(freshWriterProbe))
	openEnded := openEndedFixture || writerMode == productiveFreshOpenEnded
	if openEnded {
		args = append(args, "--allow-open-ended-git")
	}
	if os.Getenv(freshWriterProbe) == freshOpenEndedIntegration || mixedOpenEndedFixture() || reboundValidatorFixture() {
		args = append(args, openEndedFixtureRecipe(t, codex, manifest)...)
	}
	if reboundValidatorFixture() {
		args = append(args, "--max-provision-attempts", "5")
	}
	freshSteering := os.Getenv(freshWriterProbe) == "steering"
	interrupt := os.Getenv(productiveTaskRecovery) == "reviewer-interrupt" || os.Getenv(snapshotReviewerPolicyProbe) == "capture" ||
		os.Getenv(freshWriterProbe) == "handoff" || isCaptureRepairFixture(os.Getenv(freshWriterProbe)) || freshWriting || openEndedFixture
	if interrupt {
		args = append(args, "--allow-reviewer-interruption")
	}
	if os.Getenv(snapshotReviewerPolicyProbe) == "capture" || os.Getenv(freshWriterProbe) != "" ||
		productiveFreshWriterMode(writerMode) {
		args = append(args, "--allow-team-artifact-admission")
	}
	if writerMode == productiveFreshDelivery {
		createAttendedIntegrationTarget(t, ctx, git, manifest.ProjectRoot, base)
		args = append(args, "--integration-target", attendedDeliveryTarget, "--allow-integration-acceptance",
			"--allow-managed-writer-retirement", "--allow-snapshot-cleanup")
	}
	writerProfile := ""
	if productiveTaskWritableRecovery() || productiveTaskWriterEnabled() {
		writerProfile = os.Getenv("CODEX_HOME")
		args = append(args, "--writable-worker-profile", writerProfile)
	}
	if workspaceWriters {
		args = append(args, "--workspace-writers")
		if mode := os.Getenv(freshWriterProbe); os.Getenv(snapshotReviewerPolicyProbe) != "" || mode == "review" || mode == "recovery" ||
			mode == "handoff" || isCaptureRepairFixture(mode) || mode == "replacement-handoff" || freshWriting || freshSteering || openEnded || parallelGit ||
			writerMode == productiveCaptureReview || writerMode == productiveFreshHandoff || productiveFreshDeliveryMode(writerMode) {
			args = append(args, "--snapshot-reviewer-profile", writerProfile)
		}
		if productiveWorktrees {
			args = append(args, "--allow-workspace-capture")
		} else {
			args = append(args, "--allow-managed-goal-pause")
		}
		if os.Getenv(freshWriterProbe) != "" || productiveFreshWriterMode(writerMode) ||
			os.Getenv("AGENT_HARNESS_MXC_WORKTREE_PREPARATION_PROBE") == "1" || os.Getenv(productiveTaskWriter) == productiveReviewSuccessor ||
			os.Getenv(snapshotReviewerPolicyProbe) == "capture" || os.Getenv(productiveTaskWriter) == productiveCaptureReview ||
			os.Getenv("AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE") == "1" || os.Getenv("AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE") == "1" {
			pool := filepath.Join(filepath.Dir(manifest.ProjectRoot), "wt")
			if err := os.Mkdir(pool, 0700); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--workspace-pool", pool, "--workspace-base", base, "--allow-workspace-cleanup", "--allow-unused-worktree-cleanup")
			if os.Getenv("AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE") == "1" {
				args = append(args, "--allow-scratch-workspace")
			}
			if os.Getenv("AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE") == "1" || freshWriting || freshSteering {
				args = append(args, "--allow-artifact-workspace")
			}
			if os.Getenv(snapshotReviewerPolicyProbe) == "capture" || isCaptureRepairFixture(os.Getenv(freshWriterProbe)) || freshWriting || openEnded {
				args = append(args, "--allow-snapshot-cleanup")
			}
		}
		if mode := os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE"); mode == "1" || mode == "single" || mode == "mixed" {
			args = append(args, "--integration-target", "refs/heads/agent-harness/integration-continuation", "--allow-integration-acceptance")
			if mode == "mixed" {
				args = append(args, "--max-provision-attempts", "5")
			}
		}
		if mode := os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE"); mode == "1" || mode == "replacement" {
			for i := range args {
				if args[i] == "--max-concurrency" {
					args[i+1] = "3"
					break
				}
			}
		}
		if os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE") == "provision-budget" {
			args = append(args, "--max-provision-attempts", "6")
		}
		if os.Getenv("AGENT_HARNESS_MXC_RETIREMENT_PROBE") == "1" || os.Getenv("AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE") == "1" ||
			isCaptureRepairFixture(os.Getenv(freshWriterProbe)) || freshWriting || openEnded {
			args = append(args, "--allow-managed-writer-retirement")
		}
		if os.Getenv("AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE") == "1" || (os.Getenv(freshWriterProbe) != "" && !freshWriting && !freshSteering) {
			args = append(args, "--allow-workspace-capture")
		}
		if freshWriting {
			args = append(args, "--max-provision-attempts", "4")
		}
		if freshSteering {
			args = append(args, "--max-provision-attempts", "2")
		}
	}
	writerInterrupt := writerMode == "interrupt" || writerMode == "worktree-interrupt" || writerMode == "worktree-repair" || writerMode == productiveCaptureReview || os.Getenv(productiveTaskRecovery) == "workspace-writers"
	if writerInterrupt {
		args = append(args, "--allow-writer-interruption")
	}
	cmd := exec.CommandContext(ctx, harness, args...)
	cmd.Dir = manifest.ProjectRoot
	output, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok && len(exit.Stderr) < 2048 {
		t.Logf("disposable grant command: %s", exit.Stderr)
	}
	var response struct {
		Grant store.CoordinatorGrant
	}
	if err != nil || json.Unmarshal(output, &response) != nil || !response.Grant.Active || response.Grant.MissionID != plan.MissionID ||
		response.Grant.ProjectID != plan.ProjectID || response.Grant.Version != plan.Version+1 || response.Grant.SessionID != plan.SessionID ||
		response.Grant.NativeSocket != socket || response.Grant.CodexExecutable != codex || response.Grant.ArtifactGitExecutable != git ||
		response.Grant.AllowReviewerInterrupt != interrupt || response.Grant.AllowWriterInterrupt != writerInterrupt ||
		response.Grant.WritableCodexProfile != writerProfile {
		t.Fatalf("disposable artifact grant was not confirmed: %v", err)
	}
	if headlessHandoff && (response.Grant.MaxConcurrency != 1 || response.Grant.MaxProvisionAttempts != 2) {
		t.Fatal("headless handoff requires one live slot and exactly two worker provisioning attempts")
	}
	if signedInLoss && (response.Grant.MaxConcurrency != 1 || response.Grant.MaxProvisionAttempts != 1) {
		t.Fatal("signed-in loss requires one slot and one worker provisioning attempt")
	}
	return response.Grant
}

func connectProductiveArtifactCoordinator(t *testing.T, ctx context.Context, socket, profile, workspace string, anonymous bool) *productiveTaskObserver {
	t.Helper()
	control, err := connectProductiveTaskObserver(ctx, socket, profile, anonymous)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.conn.CloseNow() })
	var result struct {
		Thread                            productiveTaskThread
		ApprovalPolicy, ApprovalsReviewer string
		Sandbox                           struct {
			Type          string
			NetworkAccess bool
		}
	}
	if err := control.call(ctx, "thread/start", map[string]any{
		"cwd": workspace, "sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user", "ephemeral": true,
	}, &result); err != nil || result.Thread.ID == "" || !samePath(result.Thread.CWD, workspace) || result.Thread.Status.Type != "idle" ||
		result.Thread.Ephemeral == nil || !*result.Thread.Ephemeral || len(result.Thread.Turns) != 0 || result.ApprovalPolicy != "on-request" ||
		result.ApprovalsReviewer != "user" || result.Sandbox.Type != "readOnly" || result.Sandbox.NetworkAccess {
		t.Fatalf("native coordinator fixture did not start in the delegated workspace: %v", err)
	}
	control.threadID = result.Thread.ID
	return control
}

func callProductiveCoordinator(ctx context.Context, control *productiveTaskObserver, tool string, args any, target any) error {
	if control.grantVersion > 0 && tool != "coordinator_context" {
		body, err := json.Marshal(args)
		if err != nil {
			return err
		}
		var stamped map[string]json.RawMessage
		if err := json.Unmarshal(body, &stamped); err != nil || stamped == nil {
			return errors.New("stable fixture requires object arguments")
		}
		stamped["grant_version"] = json.RawMessage(fmt.Sprint(control.grantVersion))
		args = stamped
	}
	return callProductiveMCP(ctx, control, "agent_harness_control", tool, args, target)
}

func callProductiveMCP(ctx context.Context, control *productiveTaskObserver, server, tool string, args any, target any) error {
	var result struct {
		IsError bool
		Content []struct{ Type, Text string }
	}
	frame, err := control.requestFrame(ctx, "mcpServer/tool/call", map[string]any{
		"threadId": control.threadID, "server": server, "tool": tool, "arguments": args,
	})
	if err != nil {
		return fmt.Errorf("native MCP %s: %w", tool, err)
	}
	if frame.Error != nil && (os.Getenv("AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE") == "1" || isCaptureRepairFixture(os.Getenv(freshWriterProbe)) ||
		os.Getenv(freshWriterProbe) == "writing" || os.Getenv(freshWriterProbe) == "steering" || os.Getenv(freshWriterProbe) == "replacement-handoff" ||
		os.Getenv(freshWriterProbe) == "handoff" || os.Getenv(freshWriterProbe) == freshParallelGit || os.Getenv(freshWriterProbe) == freshPreclaimProbe) {
		return fmt.Errorf("native MCP %s: %.500s", tool, frame.Error)
	}
	if frame.Error != nil || json.Unmarshal(frame.Result, &result) != nil {
		return fmt.Errorf("native MCP %s exact response unconfirmed", tool)
	}
	if result.IsError || len(result.Content) != 1 || result.Content[0].Type != "text" || json.Unmarshal([]byte(result.Content[0].Text), target) != nil {
		return fmt.Errorf("native MCP %s returned no valid result", tool)
	}
	return nil
}

func checkProductiveMissionPause(t *testing.T, ctx context.Context, control *productiveTaskObserver) {
	t.Helper()
	var before struct {
		Version   int  `json:"mission_version"`
		Delegated bool `json:"mission_pause_delegated"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &before); err != nil || !before.Delegated || before.Version < 1 {
		t.Fatalf("mission pause capability unavailable: %+v, %v", before, err)
	}
	var pause struct {
		State   string
		Version int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_mission_paused", map[string]any{"expected_version": before.Version, "paused": true}, &pause); err != nil ||
		pause.State != core.MissionPaused || pause.Version != before.Version+1 {
		t.Fatalf("native coordinator did not pause the fixture mission: %+v, %v", pause, err)
	}
	var pausedContext struct {
		Paused  bool `json:"mission_dispatch_paused"`
		Version int  `json:"mission_version"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &pausedContext); err != nil || !pausedContext.Paused || pausedContext.Version != pause.Version {
		t.Fatalf("native coordinator did not read back the paused mission: %+v, %v", pausedContext, err)
	}
	var wait struct {
		Decision struct {
			Action string
			State  string `json:"mission_state"`
		}
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "probe-paused-reconcile"}, &wait); err != nil ||
		wait.Decision.Action != "WAIT" || wait.Decision.State != core.MissionPaused {
		t.Fatalf("native coordinator did not observe a paused continuation: %+v, %v", wait, err)
	}
	var resumed struct {
		State   string
		Version int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_mission_paused", map[string]any{"expected_version": pause.Version, "paused": false}, &resumed); err != nil ||
		resumed.State != core.MissionActive || resumed.Version != pause.Version+1 {
		t.Fatalf("native coordinator did not resume the fixture mission: %+v, %v", resumed, err)
	}
	t.Logf("native coordinator MCP confirmed mission ACTIVE v%d, PAUSED v%d with continuation WAIT, then ACTIVE v%d without dispatch", before.Version, pause.Version, resumed.Version)
}

func checkProductiveReviewerRetirement(t *testing.T, ctx context.Context, control *productiveTaskObserver, reviewer store.NativeWorkerReservation) {
	t.Helper()
	args := map[string]string{"reservation_id": reviewer.ID}
	var retired WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", args, &retired); err != nil ||
		retired.Provision.NativeSessionID != reviewer.NativeSessionID || retired.Enrollment != core.SessionRetired || retired.Execution != "OBSERVED_IDLE" {
		t.Fatalf("exact disposable reviewer enrollment was not retired: %+v, %v", retired, err)
	}
	var status WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", args, &status); err != nil ||
		status.Enrollment != core.SessionRetired || status.Observation != nil {
		t.Fatalf("retired enrollment was not read back: %+v, %v", status, err)
	}
	var native struct{ Thread productiveTaskThread }
	if err := control.call(ctx, "thread/read", map[string]any{"threadId": reviewer.NativeSessionID, "includeTurns": false}, &native); err != nil ||
		native.Thread.ID != reviewer.NativeSessionID || native.Thread.Status.Type != "idle" {
		t.Fatalf("native thread could not be read after enrollment retirement: %v", err)
	}
	t.Logf("native coordinator MCP retired exact reviewer %s from Harness and confirmed the native thread remains idle", reviewer.NativeSessionID)
}

func readProductiveArtifactApproval(t *testing.T, ctx context.Context, db *store.Store, control *productiveTaskObserver,
	grant store.CoordinatorGrant, reservationID string, assignment core.Assignment, outbox, queuedID, turnID string,
) {
	t.Helper()
	status, err := db.StatusForProject(assignment.TaskID, grant.ProjectID)
	assignment.Generation, _ = status["generation"].(int)
	receipt, receiptErr := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox)
	if err != nil || receiptErr != nil || receipt["queued_message_id"] != queuedID {
		t.Logf("approval readback could not confirm the current durable receipt: %v", errors.Join(err, receiptErr))
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	var worker WorkerStatus
	err = callProductiveCoordinator(readCtx, control, "coordinator_worker_status", map[string]string{"reservation_id": reservationID}, &worker)
	if err != nil || worker.Provision.ID != reservationID || worker.Provision.NativeSessionID != assignment.SessionID ||
		worker.Observation == nil || worker.Observation.Turn == nil || worker.Observation.Turn.ID != turnID {
		t.Logf("approval readback could not correlate the exact native turn: %v", err)
		return
	}
	t.Logf("coordinator observed native execution %s and turn %s/%s while stored delivery was %s",
		worker.Execution, turnID, worker.Observation.Turn.Status, receipt["state"])
}

func verifyProductiveArtifactAndDependency(t *testing.T, ctx context.Context, db *store.Store, database string, control *productiveTaskObserver,
	grant store.CoordinatorGrant, taskID, dependentID string, handoff map[string]any, revision, digest, claimID string,
) {
	t.Helper()
	if status, err := db.StatusForProject(dependentID, grant.ProjectID); err != nil || status["state"] != core.Pending {
		t.Fatal("worker claim released its dependent before independent acceptance")
	}
	if _, ok := handoff["version"].(int); !ok {
		t.Fatal("handoff version unavailable")
	}
	var verified struct {
		State, Revision, SHA256, Assurance string
		EvidenceID                         string `json:"evidence_id"`
	}
	err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
		"task_id": taskID, "expected_version": handoff["version"], "revision": revision,
	}, &verified)
	if err != nil || verified.State != core.Accepted || verified.Revision != revision || verified.SHA256 != digest ||
		verified.Assurance != "OBSERVED" || verified.EvidenceID == "" || verified.EvidenceID == claimID {
		t.Fatalf("independent Git acceptance was not confirmed: %+v, %v", verified, err)
	}
	readOnly, err := store.OpenReadOnly(database)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	after, err := readOnly.StatusForProject(taskID, grant.ProjectID)
	next, nextErr := readOnly.StatusForProject(dependentID, grant.ProjectID)
	if err != nil || nextErr != nil || after["state"] != core.Accepted || next["state"] != core.Ready {
		t.Fatal(errors.Join(err, nextErr, errors.New("durable accepted task and released dependent were not confirmed")))
	}
	var acceptance struct {
		Status, Revision string
		EvidenceID       string `json:"evidence_id"`
		Assurance        string `json:"decision_assurance"`
		Source           string `json:"evidence_source"`
	}
	rawAcceptance, err := json.Marshal(after["acceptance"])
	if err != nil || json.Unmarshal(rawAcceptance, &acceptance) != nil || acceptance.Status != "RECORDED" ||
		acceptance.EvidenceID != verified.EvidenceID || acceptance.Revision != revision ||
		acceptance.Assurance != "OBSERVED" || acceptance.Source != "LOCAL" {
		t.Fatalf("durable acceptance does not match the native verification result: %+v, %v", acceptance, err)
	}
	t.Logf("native MCP caller %s in the workspace delegated to coordinator %s verified revision %s with independent evidence %s and released dependent %s",
		control.threadID, grant.SessionID, revision, verified.EvidenceID, dependentID)
}

func checkNativeArtifactContinuation(t *testing.T, ctx context.Context, socket, profile string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control, worker *productiveTaskObserver, reviewer store.NativeWorkerReservation, harness, revision, digest string,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const reviewedText = "Accepted editorial input from a disposable review.\n"
	writer := "fixture-review-writer"
	if err := db.EnrollSessionForProjectRole(writer, grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	_, reviewTask, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Independently reviewed input", store.IndependentReviewGate, core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	reviewAssignment, reviewOutbox, _, err := db.ClaimAndQueueTaskDirective(reviewTask.ID, writer, grant.ProjectID, reviewTask.Version, "fixture-review-claim")
	if err != nil {
		t.Fatal(err)
	}
	const reviewQueue = "fixture-review-queue"
	if err := db.SetOutboxSubmittedUnknown(reviewOutbox, reviewQueue); err != nil {
		t.Fatal(err)
	}
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(reviewedText)))
	var reviewHandoff map[string]string
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_complete_native_handoff", map[string]string{
		"project_id": grant.ProjectID, "task_id": reviewTask.ID, "assignment_id": reviewAssignment.ID, "session_id": writer,
		"generation": fmt.Sprint(reviewAssignment.Generation), "outbox_id": reviewOutbox, "queued_message_id": reviewQueue,
		"receipt_digest": "sha256:fixture-receipt", "payload": "fixture text handoff", "kind": store.IndependentReviewGate,
		"outcome": "PASS", "review_text": reviewedText,
	}, &reviewHandoff); err != nil || reviewHandoff["assurance"] != "CLAIM" || reviewHandoff["review_artifact_id"] == "" {
		t.Fatalf("native text handoff: %+v, %v", reviewHandoff, err)
	}
	reviewEvidence, reviewArtifactID := reviewHandoff["evidence_id"], reviewHandoff["review_artifact_id"]
	var submitted store.NativeReviewArtifact
	if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{
		"task_id": reviewTask.ID, "evidence_id": reviewEvidence,
	}, &submitted); err != nil || submitted.Text != reviewedText || submitted.SHA256 != sha || reviewArtifactID != reviewEvidence {
		t.Fatalf("native coordinator text readback: %+v, %v", submitted, err)
	}
	approval := exec.CommandContext(ctx, harness, "task", "approve-review", "--project-root", binding.Manifest.ProjectRoot,
		"--task", reviewTask.ID, "--expected-version", fmt.Sprint(submitted.Version), "--evidence", reviewEvidence,
		"--reviewer", reviewer.NativeSessionID, "--revision", revision, "--submitted-artifact", "--review-sha256", sha,
		"--git", grant.ArtifactGitExecutable, "--explanation", "fixture operator approved exact text sharing", "--confirm", "--share-with-dependents")
	if output, err := approval.CombinedOutput(); err != nil || !strings.Contains(string(output), `"assurance":"OPERATOR_ATTESTED"`) {
		t.Fatalf("approval CLI did not attest the exact submitted text: %s, %v", output, err)
	}
	t.Logf("native worker submitted exact review text %s, and the coordinator read its bytes and digest before fixture approval", reviewEvidence)
	admitHandoff := func(dependencies []string) core.Task {
		t.Helper()
		_, task, err := db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, "Verify pinned disposable artifact", core.RoleReviewer,
			productiveArtifactPath, digest, dependencies)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	first := admitHandoff(nil)
	next := admitHandoff([]string{first.ID, reviewTask.ID})
	handoff := func(task core.Task, assignment core.Assignment, outbox, queue string) map[string]any {
		t.Helper()
		state, err := db.StatusForProject(task.ID, grant.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		assignment.Generation, _ = state["generation"].(int)
		if _, err := db.AcknowledgeDirectiveDelivery(grant.ProjectID, task.ID, assignment.ID, assignment.Generation,
			reviewer.NativeSessionID, outbox, queue, "sha256:fixture", "fixture-ack-"+task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.CheckpointForSession(grant.ProjectID, assignment, "fixture handoff"); err != nil {
			t.Fatal(err)
		}
		state, err = db.StatusForProject(task.ID, grant.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"task_id": task.ID, "expected_version": state["version"], "revision": revision}
	}
	a, outbox, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, first.ID, reviewer.NativeSessionID, first.Version, "fixture-initial-assignment")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "fixture-initial-queue"); err != nil {
		t.Fatal(err)
	}
	args := handoff(first, a, outbox, "fixture-initial-queue")
	// Inject loss after acceptance and before the continuation. The final
	// handoff below still runs the real Git verification tool.
	target, err := db.CoordinatorCommittedArtifactTarget(grant, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.CoordinatorAcceptArtifactForContinuation(grant, target, store.CommittedArtifactObservation{
		Path: productiveArtifactPath, Revision: revision, SHA256: digest, Size: int64(len("Agent Harness independent committed evidence fixture\n")),
	}, func() error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, socket, profile, binding.Workspace(grant.Version), true)
	var inventory struct {
		Continuations []store.PendingArtifactContinuation `json:"pending_artifact_continuations"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &inventory); err != nil || len(inventory.Continuations) != 1 ||
		inventory.Continuations[0] != (store.PendingArtifactContinuation{TaskID: first.ID, Version: target.Version, Revision: revision, EvidenceID: id}) {
		t.Fatalf("reconnected coordinator did not discover the committed continuation: %+v, %v", inventory, err)
	}
	const operation = "coordinator_verify_and_continue"
	var response struct {
		Acceptance   map[string]any `json:"acceptance"`
		Continuation map[string]any `json:"continuation"`
		Status       string         `json:"continuation_status"`
	}
	discovered := inventory.Continuations[0]
	if err := callProductiveCoordinator(ctx, fresh, operation, map[string]any{
		"task_id": discovered.TaskID, "expected_version": discovered.Version, "revision": discovered.Revision,
	}, &response); err != nil ||
		response.Status != "RECORDED" || response.Acceptance["revision"] != revision || response.Acceptance["state"] != core.Accepted {
		t.Fatalf("verification and continuation did not reach the successor: %+v, %v", response, err)
	}
	b, nextOutbox, queue := productiveTaskDispatch(t, response.Continuation, next.ID, reviewer.NativeSessionID)
	initial := store.Marshal(response)
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &response); err != nil || store.Marshal(response) != initial {
		t.Fatalf("fresh coordinator replay changed verification or queue result: %+v, %v", response, err)
	}
	inventory.Continuations = nil
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &inventory); err != nil || len(inventory.Continuations) != 0 {
		t.Fatalf("recorded native continuation remained pending: %+v, %v", inventory, err)
	}
	var terminal map[string]any
	status, err := db.StatusForProject(next.ID, grant.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	workerArgs := map[string]string{
		"project_id": grant.ProjectID, "task_id": next.ID, "assignment_id": b.ID, "session_id": reviewer.NativeSessionID,
		"generation": fmt.Sprint(status["generation"]), "outbox_id": nextOutbox,
	}
	var receipt struct {
		State         string                     `json:"state"`
		QueueID       string                     `json:"queued_message_id"`
		ReceiptDigest string                     `json:"receipt_digest"`
		Context       store.DirectiveTaskContext `json:"task_context"`
	}
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", workerArgs, &receipt); err != nil ||
		receipt.State != "SUBMITTED_UNKNOWN" || receipt.QueueID != queue || receipt.ReceiptDigest == "" || receipt.Context.RequiredGate != store.CommittedArtifactGate ||
		receipt.Context.Artifact == nil || receipt.Context.Artifact.ExpectedSHA256 != digest || len(receipt.Context.Prerequisites) != 2 {
		t.Fatalf("exact worker queue was not discoverable: %+v, %v", receipt, err)
	}
	matched := false
	for _, prerequisite := range receipt.Context.Prerequisites {
		if prerequisite.TaskID == first.ID && prerequisite.Acceptance != nil && prerequisite.Acceptance.EvidenceID == id && prerequisite.Acceptance.Revision == revision {
			matched = true
		}
	}
	if !matched {
		t.Fatal("accepted Git prerequisite was missing from the worker's native tool readback")
	}
	t.Logf("native worker rediscovered exact %s policy and accepted prerequisite %s at %s", receipt.Context.RequiredGate, first.ID, revision)
	workerArgs["prerequisite_artifact_id"] = reviewArtifactID
	var shared store.SharedReviewArtifact
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", workerArgs, &shared); err != nil ||
		shared.TaskID != reviewTask.ID || shared.Text != reviewedText || shared.SHA256 != sha {
		t.Fatalf("native worker did not receive exact shared editorial input: %+v, %v", shared, err)
	}
	delete(workerArgs, "prerequisite_artifact_id")
	t.Logf("native worker read approved shared text artifact %s with digest %s", reviewArtifactID, sha)
	workerArgs["queued_message_id"] = queue
	workerArgs["payload"], workerArgs["kind"], workerArgs["outcome"], workerArgs["digest"] = "fixture handoff", "TEST", "PASS", "sha256:fixture-claim"
	var combined map[string]string
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_complete_native_handoff", workerArgs, &combined); err != nil ||
		combined["delivery_state"] != "DELIVERED" || combined["state"] != "VERIFYING" || combined["assurance"] != "CLAIM" ||
		combined["checkpoint_id"] == "" || combined["evidence_id"] == "" {
		t.Fatalf("native worker MCP did not persist the combined handoff: %+v, %v", combined, err)
	}
	t.Logf("worker MCP recorded queue %s, checkpoint %s and CLAIM %s together", queue, combined["checkpoint_id"], combined["evidence_id"])
	status, err = db.StatusForProject(next.ID, grant.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	terminalArgs := map[string]any{"task_id": next.ID, "expected_version": status["version"], "revision": revision}
	if err := callProductiveCoordinator(ctx, fresh, operation, terminalArgs, &terminal); err != nil ||
		!strings.Contains(store.Marshal(terminal), `"action":"COMPLETE"`) {
		t.Fatalf("last accepted task did not reconcile to mission completion: %+v, %v", terminal, err)
	}
	var terminalReplay map[string]any
	if err := callProductiveCoordinator(ctx, fresh, operation, terminalArgs, &terminalReplay); err != nil ||
		store.Marshal(terminalReplay) != store.Marshal(terminal) {
		t.Fatalf("completed mission lost exact continuation readback: %+v, %v", terminalReplay, err)
	}
	var combinedReplay map[string]string
	workerArgs["receipt_digest"] = receipt.ReceiptDigest
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_complete_native_handoff", workerArgs, &combinedReplay); err != nil ||
		store.Marshal(combinedReplay) != store.Marshal(combined) {
		t.Fatalf("native worker MCP lost receipt replay after independent acceptance: %+v, %v", combinedReplay, err)
	}
	t.Logf("fresh native MCP discovered evidence %s for %s after injected interruption, queued successor %s as %s, replayed it, and cleared pending discovery before final Git verification reached COMPLETE",
		id, first.ID, next.ID, queue)
}
