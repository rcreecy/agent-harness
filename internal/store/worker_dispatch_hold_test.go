package store

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

func TestReviewerDispatchHoldPersistsAndFencesFreshClaimRoutes(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	const peer = "34567812-abcd-7abc-8abc-123456789abc"
	first := f.provision(t, "first", reviewer, core.RoleReviewer)
	second := f.provision(t, "second", peer, core.RoleReviewer)
	task := f.admitReview(t, "first-review")

	// Exercise an upgrade from a database containing observed workers already.
	if _, err := f.db.db.Exec(`DROP TABLE worker_dispatch_holds`); err != nil {
		t.Fatal(err)
	}
	f.reopen(t)
	if hold, err := f.db.CoordinatorWorkerDispatchHold(f.grant, first.ID); err != nil || hold.Held || hold.Version != 0 || hold.SessionID != reviewer {
		t.Fatalf("legacy worker hold = %+v, %v", hold, err)
	}
	hold, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, first.ID, 0, true)
	if err != nil || !hold.Held || hold.Version != 1 || hold.ReservationID != first.ID {
		t.Fatalf("setting a hold = %+v, %v", hold, err)
	}
	f.reopen(t)
	if persisted, err := f.db.CoordinatorWorkerDispatchHold(f.grant, first.ID); err != nil || persisted != hold {
		t.Fatalf("hold after reopen = %+v, %v", persisted, err)
	}
	if pool, err := f.db.UnassignedBoundNativeWorkers(f.grant, core.RoleReviewer); err != nil || !reflect.DeepEqual(pool, []string{peer}) {
		t.Fatalf("available workers = %+v, %v", pool, err)
	}
	if tasks, err := f.db.ReadyTasksForSession(f.grant.ProjectID, reviewer, 1); err != nil || len(tasks) != 0 {
		t.Fatalf("cooperative readiness advertised a held worker task: %+v, %v", tasks, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, reviewer, task.Version, "held-native"); !errors.Is(err, errWorkerDispatchHeld) {
		t.Fatalf("held worker native claim = %v", err)
	}
	if _, err := f.db.ClaimIdempotentForProject(task.ID, f.grant.ProjectID, reviewer, task.Version, "held-cooperative"); !errors.Is(err, errWorkerDispatchHeld) {
		t.Fatalf("held worker cooperative claim = %v", err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, second.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	if pending, err := f.db.ReadyDelegatedNativeTasks(f.grant, task.ID, 1); err != nil || len(pending) != 0 {
		t.Fatalf("dispatch advertised a task while both reviewers were held: %+v, %v", pending, err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, second.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	if pending, err := f.db.ReadyDelegatedNativeTasks(f.grant, task.ID, 1); err != nil || len(pending) != 1 || pending[0].ID != task.ID {
		t.Fatalf("resuming a peer did not release eligible work: %+v, %v", pending, err)
	}
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, peer, task.Version, "unrelated-native"); err != nil {
		t.Fatalf("a held reviewer prevented work by an eligible peer: %v", err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, first.ID, 0, false); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale resume = %v", err)
	}
	if resumed, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, first.ID, 1, false); err != nil || resumed.Held || resumed.Version != 2 {
		t.Fatalf("versioned resume = %+v, %v", resumed, err)
	}
	next := f.admitReview(t, "second-review")
	if _, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, next.ID, reviewer, next.Version, "resumed-native"); err != nil {
		t.Fatalf("resumed reviewer could not claim: %v", err)
	}
}

func TestReviewerDispatchHoldPreservesAssignmentAndRetryReplay(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	reservation := f.provision(t, "reviewer", reviewer, core.RoleReviewer)
	task := f.admitReview(t, "review")
	a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, reviewer, task.Version, "original")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.WithDispatchLock(func() error {
		_, proof := nativequeue.Queue(context.Background(), filepath.Join(t.TempDir(), "never-created.exe"), reviewer, "inert fixture")
		return f.db.RecordDefiniteDirectiveFailure(f.grant.ProjectID, a, outbox, proof)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, reservation.ID, 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReadDefiniteDirectiveRetryTarget(f.grant, outbox, "retry"); !errors.Is(err, errWorkerDispatchHeld) {
		t.Fatalf("fresh retry preview while held = %v", err)
	}
	if _, err := f.reserveRetry(outbox, "retry"); !errors.Is(err, errWorkerDispatchHeld) {
		t.Fatalf("fresh retry reservation while held = %v", err)
	}
	if failures, err := f.db.CoordinatorDefiniteDirectiveFailures(f.grant); err != nil || len(failures) != 1 ||
		failures[0]["outbox_id"] != outbox || failures[0]["worker_held"] != true {
		t.Fatalf("retry inventory did not report the held reviewer: %v, %v", failures, err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, reservation.ID, 1, false); err != nil {
		t.Fatal(err)
	}
	if first, err := f.reserveRetry(outbox, "retry"); err != nil || !first.Fresh || first.Assignment != a {
		t.Fatalf("resumed worker retry = %+v, %v", first, err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "fixture-queue-id"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, reservation.ID, 2, true); err != nil {
		t.Fatal(err)
	}
	if replay, err := f.reserveRetry(outbox, "retry"); err != nil || replay.Fresh || !replay.Replayed || replay.QueuedMessageID != "fixture-queue-id" {
		t.Fatalf("hold changed exact retry readback = %+v, %v", replay, err)
	}
	if _, err := f.db.CheckpointForSession(f.grant.ProjectID, a, `{"fixture":"work retained"}`); err != nil {
		t.Fatalf("hold changed the current assignment's write authority: %v", err)
	}
}

func TestReviewerDispatchHoldVerifiesGrantRoleAndTerminalReadback(t *testing.T) {
	f := newWorkerHoldFixture(t)
	const reviewer = "12345678-abcd-7abc-8abc-123456789abc"
	const implementer = "34567812-abcd-7abc-8abc-123456789abc"
	r := f.provision(t, "reviewer", reviewer, core.RoleReviewer)
	i := f.provision(t, "implementer", implementer, core.RoleImplementation)
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, i.ID, 0, true); err == nil {
		t.Fatal("reviewer control accepted an implementation worker")
	}
	foreign := f.grant
	foreign.ProjectID = "foreign"
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(foreign, r.ID, 0, true); err == nil {
		t.Fatal("foreign grant changed the hold")
	}
	hold, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, r.ID, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.db.Exec(`UPDATE missions SET status='COMPLETED' WHERE id=?`, f.grant.MissionID); err != nil {
		t.Fatal(err)
	}
	if got, err := f.db.CoordinatorWorkerDispatchHold(f.grant, r.ID); err != nil || got != hold {
		t.Fatalf("terminal mission lost authorized hold readback: %+v, %v", got, err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, r.ID, hold.Version, false); err == nil {
		t.Fatal("terminal mission allowed a hold mutation")
	}
	if _, err := f.db.RevokeCoordinatorGrant(f.grant.ProjectID, f.grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorWorkerDispatchHold(f.grant, r.ID); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked grant readback = %v", err)
	}
	if _, err := f.db.CoordinatorSetWorkerDispatchHold(f.grant, r.ID, hold.Version, false); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked grant mutation = %v", err)
	}
	var events int
	if err := f.db.db.QueryRow(`SELECT count(*) FROM events WHERE kind='WORKER_DISPATCH_HOLD_CHANGED'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("hold changes audit count = %d, %v", events, err)
	}
}

type workerHoldFixture struct {
	db    *Store
	path  string
	grant CoordinatorGrant
}

func newWorkerHoldFixture(t *testing.T) *workerHoldFixture {
	t.Helper()
	f := &workerHoldFixture{path: filepath.Join(t.TempDir(), "worker-hold.db")}
	f.reopen(t)
	t.Cleanup(func() { f.db.Close() })
	const project, coordinator = "lab", "coordinator"
	if err := f.db.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	m, _, err := f.db.AdmitProjectTask(project, "Review the fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := f.db.IssueCoordinatorDispatchGrant(project, m.MissionID, coordinator, 0, 2, coordinatorExecutableFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	f.grant = issueNativeWorkerFixture(t, f.db, grant)
	return f
}

func (f *workerHoldFixture) reopen(t *testing.T) {
	t.Helper()
	if f.db != nil {
		if err := f.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if f.db, err = Open(f.path); err != nil {
		t.Fatal(err)
	}
}

func (f *workerHoldFixture) provision(t *testing.T, requestID, sessionID, role string) NativeWorkerReservation {
	t.Helper()
	reservation, err := f.db.ReserveNativeWorker(f.grant, requestID, role)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := f.db.FinishNativeWorker(f.grant, reservation.ID, NativeWorkerObserved, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return worker
}

func (f *workerHoldFixture) admitReview(t *testing.T, requestID string) core.Task {
	t.Helper()
	task, err := f.db.CoordinatorAdmitTask(f.grant, requestID, "Review the fixture output", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (f *workerHoldFixture) reserveRetry(outboxID, requestID string) (NativeDirectiveRetry, error) {
	var retry NativeDirectiveRetry
	err := f.db.WithDispatchLock(func() error {
		var err error
		retry, err = f.db.ReserveDefiniteDirectiveRetry(f.grant, outboxID, requestID)
		return err
	})
	return retry, err
}
