package store

import (
	"errors"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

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
