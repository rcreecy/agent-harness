package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

func TestWriterArchiveRecoveryBindingAndLegacyReservation(t *testing.T) {
	f := newWorkerHoldFixture(t)
	opted := f.grant
	opted.MaxConcurrency = 1
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	writer := f.provision(t, "writer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	if err := f.db.WithDispatchLock(func() error {
		_, err := f.db.ReserveUnusedWriterRetirementWithLockHeld(f.grant, writer)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	recovery := f.grant
	recovery.CodexExecutable = ""
	recovery.Version++
	recovery.SessionID = "replacement"
	if err := f.db.EnrollSessionForProject(recovery.SessionID, recovery.ProjectID); err != nil {
		t.Fatal(err)
	}
	setGrant := func(grant CoordinatorGrant) {
		t.Helper()
		tx, err := f.db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_ISSUED", "fixture"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	wrongRuntime := recovery
	wrongRuntime.WritableCodexProfile = filepath.Join(t.TempDir(), "different-profile")
	setGrant(wrongRuntime)
	if got, _, err := f.db.CoordinatorRecoverableWriterRetirement(wrongRuntime, writer.ID); err != nil || got.ID != "" {
		t.Fatalf("incorrect runtime saw another archive: %+v, %v", got, err)
	}
	setGrant(recovery)
	if _, _, err := f.db.CoordinatorRecoverableWriterRetirement(f.grant, writer.ID); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale grant saw previous archive: %v", err)
	}
	if got, finished, err := f.db.CoordinatorRecoverableWriterRetirement(recovery, ""); err != nil || got.ID != writer.ID || finished {
		t.Fatalf("recovery did not discover the exact archive: %+v, %t, %v", got, finished, err)
	}
	if _, err := f.db.ReserveNativeWorker(recovery, "not-a-retirement", core.RoleReviewer); err == nil {
		t.Fatal("recovery grant provisioned a reviewer")
	}
	if _, err := f.db.CoordinatorAdmitTask(recovery, "not-planning", "Do not admit this task", "TEST", core.RoleReviewer, nil); err == nil {
		t.Fatal("recovery grant admitted a task")
	}
	for _, column := range []string{"runtime_socket", "runtime_profile"} {
		if _, err := f.db.db.Exec(`ALTER TABLE writable_worker_retirements DROP COLUMN ` + column); err != nil {
			t.Fatal(err)
		}
	}
	f.reopen(t)
	if got, _, err := f.db.CoordinatorRecoverableWriterRetirement(recovery, ""); err != nil || got.ID != "" {
		t.Fatalf("recovery trusted a migrated archive without a runtime pin: %+v, %v", got, err)
	}
	if fenced, err := f.db.WritableWorkerFenceExists(recovery.ProjectID); err != nil || !fenced {
		t.Fatalf("legacy archive lost its checkout fence: %v, %v", fenced, err)
	}
	if _, err := f.db.IssueCoordinatorWriterRecoveryGrant(recovery.ProjectID, recovery.MissionID, recovery.SessionID, recovery.Version,
		recovery.NativeSocket, recovery.WritableCodexProfile); err == nil || !strings.Contains(err.Error(), "unfinished archive") {
		t.Fatalf("operator could issue a recovery grant without a pinned archive: %v", err)
	}
	setGrant(f.grant)
	if err := f.db.WithDispatchLock(func() error {
		fresh, err := f.db.ReserveUnusedWriterRetirementWithLockHeld(f.grant, writer)
		if fresh || err != nil {
			t.Fatalf("original replay acquired another archive attempt: %v, %v", fresh, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	setGrant(recovery)
	if got, finished, err := f.db.CoordinatorRecoverableWriterRetirement(recovery, ""); err != nil || got.ID != writer.ID || finished {
		t.Fatalf("original replay did not pin the legacy archive: %+v, %t, %v", got, finished, err)
	}
}

func TestUnconfirmedWriterRetirementBlocksCompletionAndResume(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const session = "coordinator"
	ready, err := f.db.ReadyTasksForSession(f.grant.ProjectID, session, 1)
	if err != nil || len(ready) != 1 {
		t.Fatalf("completion fixture task: %+v, %v", ready, err)
	}
	a, err := f.db.ClaimIdempotentForProject(ready[0].ID, f.grant.ProjectID, session, ready[0].Version, "finish-fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Checkpoint(a, "fixture handoff"); err != nil {
		t.Fatal(err)
	}
	evidence, err := f.db.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	opted := f.grant
	opted.MaxConcurrency = 1
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	worker := f.provision(t, "writer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	if err := f.db.WithDispatchLock(func() error {
		_, err := f.db.ReserveUnusedWriterRetirementWithLockHeld(f.grant, worker)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	inspection, err := OpenReadOnly(f.path)
	if err != nil {
		t.Fatal(err)
	}
	report, err := inspection.ReconcileReport(f.grant.ProjectID, t.TempDir())
	if closeErr := inspection.Close(); err != nil || closeErr != nil {
		t.Fatalf("read-only reconciliation: %v, close: %v", err, closeErr)
	}
	items := report["unresolved_writer_retirement_items"].([]map[string]string)
	if report["action"] != "MANUAL_RECONCILE_REQUIRED" || report["unresolved_writer_retirements"] != 1 ||
		len(items) != 1 || items[0]["reservation_id"] != worker.ID || items[0]["mission_id"] != f.grant.MissionID {
		t.Fatalf("read-only recovery report lost archive attempt: %+v", report)
	}
	result, err := f.db.ContinueMission(f.grant.ProjectID, f.grant.MissionID, "wait-for-archive")
	if err != nil || result["action"] != "WAIT" || result["completion_blockers"].(map[string]int)["unresolved_writer_retirements"] != 1 {
		t.Fatalf("unconfirmed archive did not block completion: %+v, %v", result, err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	generation, err := f.db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ResumeDispatchWithManifest(f.grant.ProjectID, session, generation, nil); err == nil || !strings.Contains(err.Error(), "writer retirements") {
		t.Fatalf("unconfirmed archive did not block dispatch resume: %v", err)
	}
	if err := f.db.WithDispatchLock(func() error { return f.db.FinishUnusedWriterRetirementWithLockHeld(f.grant, worker) }); err != nil {
		t.Fatal(err)
	}
	report, err = f.db.ReconcileReport(f.grant.ProjectID, t.TempDir())
	if err != nil || report["unresolved_writer_retirements"] != 0 {
		t.Fatalf("confirmed archive remained visible as unconfirmed: %+v, %v", report, err)
	}
	if err := f.db.ResumeDispatchWithManifest(f.grant.ProjectID, session, generation, nil); err != nil {
		t.Fatal(err)
	}
	result, err = f.db.ContinueMission(f.grant.ProjectID, f.grant.MissionID, "finish-after-archive")
	if err != nil || result["action"] != "COMPLETE" || result["mission_state"] != core.MissionCompleted {
		t.Fatalf("confirmed retirement did not permit completion: %+v, %v", result, err)
	}
}

func TestWritableWorkerDispatchHoldPreservesCheckoutAndAssignment(t *testing.T) {
	f := newWorkerHoldFixture(t)
	opted := f.grant
	opted.MaxConcurrency = 1
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	writer := f.provision(t, "writer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	task, err := f.db.CoordinatorAdmitTask(f.grant, "ready", "Produce a bounded fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	hold, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, writer.ID, 0, true)
	if err != nil || !hold.Held || hold.Version != 1 || hold.Role != core.RoleImplementation || hold.SessionID != writer.NativeSessionID {
		t.Fatalf("hold the exact writer: %+v, %v", hold, err)
	}
	f.reopen(t)
	if got, err := f.db.CoordinatorWorkerDispatchHold(f.grant, writer.ID); err != nil || got != hold {
		t.Fatalf("hold after restart: %+v, %v", got, err)
	}
	if pool, err := f.db.UnassignedBoundNativeWorkers(f.grant, core.RoleImplementation); err != nil || len(pool) != 0 {
		t.Fatalf("held writer appeared in the pool: %v, %v", pool, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, writer.NativeSessionID, task.Version, "held"); !errors.Is(err, errWorkerDispatchHeld) {
		t.Fatalf("held native claim: %v", err)
	}
	if _, err := f.db.ReserveNativeWorker(f.grant, "second-writer", core.RoleImplementation); err == nil {
		t.Fatal("holding the writer allowed another checkout owner")
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, writer.ID, 0, false); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale release: %v", err)
	}
	hold, err = f.db.CoordinatorSetWorkerDispatchHold(f.grant, writer.ID, hold.Version, false)
	if err != nil || hold.Held || hold.Version != 2 {
		t.Fatalf("release the hold: %+v, %v", hold, err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, writer.NativeSessionID, task.Version, "released")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, writer.ID, hold.Version, true); err != nil {
		t.Fatal(err)
	}
	if err := f.db.WithDispatchLock(func() error {
		_, proof := nativequeue.Queue(t.Context(), filepath.Join(t.TempDir(), "never-created.exe"), writer.NativeSessionID, "inert fixture")
		return f.db.RecordDefiniteDirectiveFailure(f.grant.ProjectID, a, outbox, proof)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.reserveRetry(outbox, "held-retry"); !errors.Is(err, errWorkerDispatchHeld) {
		t.Fatalf("held writer retry: %v", err)
	}
	if _, err := f.db.CheckpointForSession(f.grant.ProjectID, a, "fixture handoff"); err != nil {
		t.Fatalf("hold revoked active ownership: %v", err)
	}
}

func TestUnusedWriterRetirementKeepsFenceUntilObservedCompletion(t *testing.T) {
	f := newWorkerHoldFixture(t)
	opted := f.grant
	opted.MaxConcurrency = 1
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	worker := f.provision(t, "writer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	task, err := f.db.CoordinatorAdmitTask(f.grant, "ready", "Produce a bounded fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	reserve := func(w NativeWorkerReservation) (fresh bool, err error) {
		err = f.db.WithDispatchLock(func() error {
			fresh, err = f.db.ReserveUnusedWriterRetirementWithLockHeld(f.grant, w)
			return err
		})
		return
	}
	if fresh, err := reserve(worker); err != nil || !fresh {
		t.Fatalf("initial archive reservation: fresh=%t %v", fresh, err)
	}
	f.reopen(t)
	if fresh, err := reserve(worker); err != nil || fresh {
		t.Fatalf("archive reservation after restart: fresh=%t %v", fresh, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, worker.NativeSessionID, task.Version, "late-work"); err == nil {
		t.Fatal("unconfirmed archive permitted new work")
	}
	if _, err := f.db.ReserveNativeWorker(f.grant, "other", core.RoleImplementation); err == nil {
		t.Fatal("unconfirmed archive permitted replacement")
	}
	if err := f.db.WithDispatchLock(func() error { return f.db.FinishUnusedWriterRetirementWithLockHeld(f.grant, worker) }); err != nil {
		t.Fatal(err)
	}
	if fenced, err := f.db.WritableWorkerFenceExists(f.grant.ProjectID); err != nil || fenced {
		t.Fatalf("verified archive retained its fence: %t, %v", fenced, err)
	}
	if err := f.db.EnrollSessionForProjectRole(worker.NativeSessionID, f.grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if pool, err := f.db.UnassignedBoundNativeWorkers(f.grant, core.RoleImplementation); err != nil || len(pool) != 0 {
		t.Fatalf("re-enrollment revived the archived allocation: %v, %v", pool, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, worker.NativeSessionID, task.Version, "reanimated"); err == nil {
		t.Fatal("re-enrollment revived old writer authority")
	}
	next := f.provision(t, "replacement", "d2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, next.NativeSessionID, task.Version, "work"); err != nil {
		t.Fatal(err)
	}
	if fresh, err := reserve(next); err == nil || fresh {
		t.Fatal("worker with assignment history became eligible for unused retirement")
	}
}

func TestWritableWorkerFenceSurvivesGrantRevocationAndRestart(t *testing.T) {
	f := newWorkerHoldFixture(t)
	opted := f.grant
	opted.MaxConcurrency = 1
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	reviewer := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	review := f.admitReview(t, "review-task")
	// A live preexisting grant assignment blocks creation of the project fence.
	_, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, review.ID, reviewer.NativeSessionID, review.Version, "review")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveNativeWorker(f.grant, "writer", core.RoleImplementation); err == nil {
		t.Fatal("authorized a writer while an assignment already owned the checkout")
	}

	f = newWorkerHoldFixture(t)
	opted = f.grant
	opted.MaxConcurrency = 1
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	reviewer = f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	review = f.admitReview(t, "review-task")
	writer := f.provision(t, "writer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	if _, err := f.db.ReserveNativeWorker(f.grant, "other-writer", core.RoleImplementation); err == nil {
		t.Fatal("authorized a second writer")
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, review.ID, reviewer.NativeSessionID, review.Version, "review"); err == nil {
		t.Fatal("reviewer claimed a task in the fenced checkout")
	}
	task, err := f.db.CoordinatorAdmitTask(f.grant, "next", "Make the bounded fixture change", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !task.NativeRequired {
		// The native-required flag is read from authoritative task state.
		state, err := f.db.StatusForProject(task.ID, f.grant.ProjectID)
		if err != nil || state["native_required"] != true {
			t.Fatalf("writable task was not pinned to native routing: %+v, %v", state, err)
		}
	}
	ready, err := f.db.ReadyDelegatedNativeTasks(f.grant, "", 4)
	if err != nil || len(ready) != 1 || ready[0].ID != task.ID {
		t.Fatalf("fenced reviewer appeared as a candidate: %+v, %v", ready, err)
	}
	grant, err := f.db.RevokeCoordinatorGrant(f.grant.ProjectID, f.grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, writer.NativeSessionID, task.Version, "stale"); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale writer grant retained authority: %v", err)
	}
	legacy, err := f.db.IssueCoordinatorDispatchGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 2, grant.CodexExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.EnrollSessionForProjectRole("legacy-reviewer", legacy.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(legacy, review.ID, "legacy-reviewer", review.Version, "legacy"); err == nil {
		t.Fatal("replacing the existing grant cleared the checkout fence")
	}
	cooperative, err := f.db.ReadyTasks(legacy.ProjectID, 10)
	if err != nil || len(cooperative) != 0 {
		t.Fatalf("cooperative listing offered work under the persistent fence: %+v, %v", cooperative, err)
	}
}
