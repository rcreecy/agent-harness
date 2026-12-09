package store

import (
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestRetireDelegatedReviewerPreservesOutstandingOwnership(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	planning.CodexExecutable = coordinatorExecutableFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	provision := func(request, thread string) NativeWorkerReservation {
		t.Helper()
		reserved, err := s.ReserveNativeWorker(grant, request, core.RoleReviewer)
		if err != nil {
			t.Fatal(err)
		}
		worker, err := s.FinishNativeWorker(grant, reserved.ID, NativeWorkerObserved, thread)
		if err != nil {
			t.Fatal(err)
		}
		return worker
	}
	busy := provision("busy", workerFixtureUUID)
	idle := provision("idle", "12345678-4321-7abc-8abc-123456789abc")
	task, err := s.CoordinatorAdmitTask(grant, "work", "Review fixture", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := s.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, busy.NativeSessionID, task.Version, "busy-claim")
	if err != nil {
		t.Fatal(err)
	}
	retire := func(worker NativeWorkerReservation) error {
		return s.WithDispatchLock(func() error { return s.RetireDelegatedReviewerWithLockHeld(grant, worker) })
	}
	if err := retire(busy); err == nil || !strings.Contains(err.Error(), "live ownership") {
		t.Fatalf("busy reviewer was not fenced: %v", err)
	}
	if state, err := s.AssignmentTaskState(grant.ProjectID, assignment); err != nil || state != core.Assigned {
		t.Fatalf("failed retirement altered ownership: %v, %v", state, err)
	}
	if _, err := s.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox); err != nil {
		t.Fatalf("failed retirement removed its directive: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE assignments SET state='QUARANTINED' WHERE id=?`, assignment.ID); err != nil {
		t.Fatal(err)
	}
	if err := retire(busy); err == nil || !strings.Contains(err.Error(), "unresolved native effect") {
		t.Fatalf("quarantined reviewer with unresolved delivery was not fenced: %v", err)
	}
	forged := idle
	forged.NativeSessionID = busy.NativeSessionID
	if err := retire(forged); err == nil {
		t.Fatal("forged reservation reached retirement")
	}
	for range 2 {
		if err := retire(idle); err != nil {
			t.Fatal(err)
		}
	}
	if _, enrollment, err := s.CoordinatorNativeWorker(grant, idle.ID); err != nil || enrollment != core.SessionRetired {
		t.Fatalf("retirement was not persisted: %s, %v", enrollment, err)
	}
	if err := s.EnrollSessionForProjectRole(idle.NativeSessionID, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if err := retire(idle); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("retirement replay affected the replacement enrollment: %v", err)
	}
	if _, enrollment, err := s.CoordinatorNativeWorker(grant, idle.ID); err != nil || enrollment != core.SessionEnrolled {
		t.Fatalf("retirement replay changed the re-enrolled reviewer: %s, %v", enrollment, err)
	}
	var events int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='NATIVE_REVIEWER_ENROLLMENT_RETIRED'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("retirement replay created %d events: %v", events, err)
	}
	if _, err := s.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if err := retire(idle); err == nil {
		t.Fatal("revoked grant retained retirement access")
	}
}
