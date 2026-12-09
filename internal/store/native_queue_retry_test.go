package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

func TestReserveDefiniteDirectiveRetrySpendsOnceAcrossRestart(t *testing.T) {
	fixture := newDirectiveRetryFixture(t, false)
	fixture.recordFailure(t)
	const request = "retry-request"
	preview, err := fixture.db.ReadDefiniteDirectiveRetryTarget(fixture.grant, fixture.outbox, request)
	if err != nil || preview.Fresh || preview.Replayed || preview.State != "FAILED_DEFINITE" ||
		preview.OutboxID != fixture.outbox || preview.Assignment != fixture.assignment || preview.Objective != "Retry the original fixture task" {
		t.Fatalf("preview = %+v, %v", preview, err)
	}
	first, err := fixture.reserve(request)
	if err != nil || !first.Fresh || first.Replayed || first.State != "PENDING" || first.Assignment != fixture.assignment || first.OutboxID != fixture.outbox {
		t.Fatalf("reservation = %+v, %v", first, err)
	}
	if err := fixture.db.Close(); err != nil {
		t.Fatal(err)
	}
	fixture.db, err = Open(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := fixture.reserve(request); err != nil || replay.Fresh || !replay.Replayed || replay.State != "PENDING" || replay.Assignment != first.Assignment {
		t.Fatalf("restart replay of unresolved retry = %+v, %v", replay, err)
	}
	fixture.recordFailure(t)
	if replay, err := fixture.db.ReadDefiniteDirectiveRetryTarget(fixture.grant, fixture.outbox, request); err != nil || replay.Fresh || !replay.Replayed || replay.State != "FAILED_DEFINITE" {
		t.Fatalf("replay after the retry also failed before launch = %+v, %v", replay, err)
	}
	if replay, err := fixture.reserve(request); err != nil || replay.Fresh || !replay.Replayed || replay.State != "FAILED_DEFINITE" {
		t.Fatalf("consumed retry = %+v, %v", replay, err)
	}
	if _, err := fixture.reserve("try-again"); err == nil {
		t.Fatal("new request bypassed the exhausted retry budget")
	}
	var assignments, directives, retries int
	if err := fixture.db.db.QueryRow(`SELECT (SELECT count(*) FROM assignments),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE'),
		(SELECT count(*) FROM events WHERE kind='DIRECTIVE_RETRY_RESERVED' AND assignment_id=?)`,
		fixture.assignment.ID).Scan(&assignments, &directives, &retries); err != nil || assignments != 1 || directives != 1 || retries != 1 {
		t.Fatalf("retry altered assignment or directive cardinality: %d/%d/%d, %v", assignments, directives, retries, err)
	}
}

func TestReservedDirectiveRetryFencesCheckpointUntilSubmission(t *testing.T) {
	fixture := newDirectiveRetryFixture(t, false)
	fixture.recordFailure(t)
	if retry, err := fixture.reserve("retry-first"); err != nil || !retry.Fresh {
		t.Fatalf("reservation = %+v, %v", retry, err)
	}
	const payload = `{"fixture":"checkpoint"}`
	if _, err := fixture.db.CheckpointForSession(fixture.grant.ProjectID, fixture.assignment, payload); !errors.Is(err, errNativeDirectiveRetryPending) {
		t.Fatalf("checkpoint passed a pending reserved retry: %v", err)
	}
	if state, err := fixture.db.AssignmentTaskState(fixture.grant.ProjectID, fixture.assignment); err != nil || state != core.Assigned {
		t.Fatalf("rejected checkpoint changed ownership: %s, %v", state, err)
	}
	if err := fixture.db.SetOutboxSubmittedUnknown(fixture.outbox, "fixture-retry-submission"); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.CheckpointForSession(fixture.grant.ProjectID, fixture.assignment, payload); err != nil {
		t.Fatalf("checkpoint after native submission failed: %v", err)
	}
	if replay, err := fixture.reserve("retry-first"); err != nil || replay.Fresh || !replay.Replayed ||
		replay.State != "SUBMITTED_UNKNOWN" || replay.QueuedMessageID != "fixture-retry-submission" {
		t.Fatalf("retry replay did not recover the exact queue receipt: %+v, %v", replay, err)
	}
	var checkpoints int
	if err := fixture.db.db.QueryRow(`SELECT count(*) FROM checkpoints WHERE assignment_id=?`, fixture.assignment.ID).Scan(&checkpoints); err != nil || checkpoints != 1 {
		t.Fatalf("checkpoint counts before and after retry outcome = %d, %v", checkpoints, err)
	}
}

func TestDefiniteDirectiveRetryCannotReserveAfterCheckpoint(t *testing.T) {
	fixture := newDirectiveRetryFixture(t, false)
	fixture.recordFailure(t)
	if _, err := fixture.db.CheckpointForSession(fixture.grant.ProjectID, fixture.assignment, `{"fixture":"checkpoint first"}`); err != nil {
		t.Fatal(err)
	}
	if retry, err := fixture.reserve("checkpoint-first"); err == nil || retry.Fresh {
		t.Fatalf("checkpointed assignment acquired retry authority: %+v, %v", retry, err)
	}
	var state string
	var marker bool
	if err := fixture.db.db.QueryRow(`SELECT state,EXISTS(SELECT 1 FROM idempotency WHERE scope=? AND request_id='once')
		FROM outbox WHERE id=?`, nativeDirectiveRetryScope+fixture.assignment.ID, fixture.outbox).Scan(&state, &marker); err != nil || state != "FAILED_DEFINITE" || marker {
		t.Fatalf("rejected reservation changed outbox or budget: %s/%v, %v", state, marker, err)
	}
}

func TestDefiniteDirectiveRetryRejectsUncertainUnsupportedAndUnavailableClaims(t *testing.T) {
	for _, state := range []string{"PENDING", "UNKNOWN", "SUBMITTED_UNKNOWN", "DELIVERED", "RECONCILED_UNKNOWN", "unproven FAILED_DEFINITE", "retired worker", "paused dispatch", "quarantined claim", "ambiguous legacy directives"} {
		t.Run(state, func(t *testing.T) {
			fixture := newDirectiveRetryFixture(t, false)
			s := fixture.db
			grant, a, outbox := fixture.grant, fixture.assignment, fixture.outbox
			switch state {
			case "UNKNOWN", "RECONCILED_UNKNOWN":
				if err := s.SetOutboxState(outbox, "UNKNOWN"); err != nil {
					t.Fatal(err)
				}
				if state == "RECONCILED_UNKNOWN" {
					if _, err := s.ReconcileUnknownOutbox(grant.ProjectID, outbox, "reconcile", "operator records uncertainty"); err != nil {
						t.Fatal(err)
					}
				}
			case "SUBMITTED_UNKNOWN", "DELIVERED":
				if err := s.SetOutboxSubmittedUnknown(outbox, "fixture-message"); err != nil {
					t.Fatal(err)
				}
				if state == "DELIVERED" {
					if _, err := s.AcknowledgeDirectiveDelivery(grant.ProjectID, a.TaskID, a.ID, a.Generation, a.SessionID,
						outbox, "fixture-message", "sha256:simulated-receipt", "delivery"); err != nil {
						t.Fatal(err)
					}
				}
			case "unproven FAILED_DEFINITE":
				if _, err := s.db.Exec(`UPDATE outbox SET state='FAILED_DEFINITE' WHERE id=?`, outbox); err != nil {
					t.Fatal(err)
				}
			case "retired worker":
				fixture.recordFailure(t)
				if err := s.RetireSession(grant.ProjectID, a.SessionID); err != nil {
					t.Fatal(err)
				}
			case "paused dispatch":
				fixture.recordFailure(t)
				if err := s.PauseDispatch(); err != nil {
					t.Fatal(err)
				}
			case "quarantined claim":
				fixture.recordFailure(t)
				if _, err := s.RecoverStaleAssignment(grant.ProjectID, a.TaskID, a.Generation, "operator confirmed stopped writer"); err != nil {
					t.Fatal(err)
				}
			case "ambiguous legacy directives":
				fixture.recordFailure(t)
				if _, err := s.QueueTaskDirective(a, grant.ProjectID); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := fixture.reserve("must-reject"); err == nil || got.Fresh {
				t.Fatalf("unsupported retry = %+v, %v", got, err)
			}
		})
	}
}

func TestDefiniteDirectiveRetryRejectsForeignOrChangedSocketGrant(t *testing.T) {
	fixture := newDirectiveRetryFixture(t, true)
	fixture.recordFailure(t)
	grant := fixture.grant
	const foreign = "foreign-project"
	if err := fixture.db.EnrollSessionForProject("other-coordinator", foreign); err != nil {
		t.Fatal(err)
	}
	m, _, err := fixture.db.AdmitProjectTask(foreign, "foreign task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	foreignGrant, err := fixture.db.IssueCoordinatorDispatchGrant(foreign, m.MissionID, "other-coordinator", 0, 2, grant.CodexExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.db.ReadDefiniteDirectiveRetryTarget(foreignGrant, fixture.outbox, "foreign-request"); err == nil {
		t.Fatal("a foreign grant discovered the private route")
	}
	if preview, err := fixture.db.ReadDefiniteDirectiveRetryTarget(grant, fixture.outbox, "retry"); err != nil || preview.Assignment != fixture.assignment || preview.Fresh || preview.Replayed {
		t.Fatalf("the original socket route did not match: %+v, %v", preview, err)
	}
	unbound, err := fixture.db.IssueCoordinatorDispatchGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 2, grant.CodexExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.reserve("stale-grant"); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale granted route = %v", err)
	}
	fixture.grant = unbound
	if _, err := fixture.reserve("default-route"); err == nil {
		t.Fatal("a default route took over the socket-bound worker")
	}
}

func TestDefiniteDirectiveRetryAuditFailureRollsBackReservation(t *testing.T) {
	fixture := newDirectiveRetryFixture(t, false)
	fixture.recordFailure(t)
	if _, err := fixture.db.db.Exec(`CREATE TRIGGER fixture_retry_audit_failure BEFORE INSERT ON events
		WHEN NEW.kind='DIRECTIVE_RETRY_RESERVED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if got, err := fixture.reserve("retry"); err == nil || got.Fresh {
		t.Fatalf("failed audit reported a retry reservation: %+v, %v", got, err)
	}
	preview, err := fixture.db.ReadDefiniteDirectiveRetryTarget(fixture.grant, fixture.outbox, "retry")
	if err != nil || preview.Replayed || preview.State != "FAILED_DEFINITE" {
		t.Fatalf("failed audit mutated the attempt: %+v, %v", preview, err)
	}
}

type directiveRetryFixture struct {
	db         *Store
	path       string
	grant      CoordinatorGrant
	assignment core.Assignment
	outbox     string
}

func newDirectiveRetryFixture(t *testing.T, socket bool) *directiveRetryFixture {
	t.Helper()
	fixture := &directiveRetryFixture{path: filepath.Join(t.TempDir(), "retry.db")}
	var err error
	fixture.db, err = Open(fixture.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fixture.db.Close() })
	s := fixture.db
	const project, coordinator = "lab", "coordinator"
	if err := s.EnrollSessionForProject(coordinator, project); err != nil {
		t.Fatal(err)
	}
	m, task, err := s.AdmitProjectTaskForRole(project, "Retry the original fixture task", "TEST", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorDispatchGrant(project, m.MissionID, coordinator, 0, 2, coordinatorExecutableFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if socket {
		grant = issueNativeWorkerFixture(t, s, grant)
		reservation, err := s.ReserveNativeWorker(grant, "provision", core.RoleImplementation)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, workerFixtureUUID); err != nil {
			t.Fatal(err)
		}
	} else if err := s.EnrollSessionForProjectRole(workerFixtureUUID, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	fixture.grant = grant
	fixture.assignment, fixture.outbox, _, err = s.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, workerFixtureUUID, task.Version, "first-attempt")
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f *directiveRetryFixture) recordFailure(t *testing.T) {
	t.Helper()
	if err := f.db.WithDispatchLock(func() error {
		// A missing file ensures that the real adapter observes no launch. The
		// test never sends a native directive or starts a Codex process.
		_, proof := nativequeue.Queue(context.Background(), filepath.Join(t.TempDir(), "missing-fixture-codex.exe"), f.assignment.SessionID, "fixture")
		return f.db.RecordDefiniteDirectiveFailure(f.grant.ProjectID, f.assignment, f.outbox, proof)
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *directiveRetryFixture) reserve(request string) (NativeDirectiveRetry, error) {
	var retry NativeDirectiveRetry
	err := f.db.WithDispatchLock(func() error {
		var err error
		retry, err = f.db.ReserveDefiniteDirectiveRetry(f.grant, f.outbox, request)
		return err
	})
	return retry, err
}
