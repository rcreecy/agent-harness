package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

func TestDefiniteDirectiveFailureRequiresTrustedExactAttempt(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const session = "12345678-abcd-7abc-8abc-123456789abc"
	mission, task, outbox := completionDirectiveFixture(t, s, "lab", session)
	assignment := core.Assignment{TaskID: task.ID, Generation: 1, SessionID: session}
	if err := s.db.QueryRow(`SELECT id FROM assignments WHERE task_id=? AND generation=1`, task.ID).Scan(&assignment.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDefiniteDirectiveFailure("lab", assignment, outbox, errors.New("fake pre-launch failure")); err == nil {
		t.Fatal("free-form failure was treated as adapter evidence")
	}
	_, proof := nativequeue.Queue(context.Background(), filepath.Join(t.TempDir(), "nonexistent-codex.exe"), session, "inert fixture")
	if !nativequeue.NotStarted(proof) {
		t.Fatalf("missing executable did not establish pre-launch failure: %v", proof)
	}
	if err := s.RecordDefiniteDirectiveFailure("foreign", assignment, outbox, proof); err == nil {
		t.Fatal("foreign project recorded a native failure")
	}
	if err := s.RecordDefiniteDirectiveFailure(mission.ProjectID, assignment, outbox, proof); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDefiniteDirectiveFailure(mission.ProjectID, assignment, outbox, proof); err == nil {
		t.Fatal("completed failure disposition was overwritten")
	}
	status, err := s.HistoricalDirectiveStatus(mission.ProjectID, assignment, outbox)
	if err != nil || status["state"] != "FAILED_DEFINITE" {
		t.Fatalf("definite failure was not durable: %v, %v", status, err)
	}
	report, err := s.ReconcileReport(mission.ProjectID, "")
	if err != nil || report["action"] != "REVIEW_DEFINITE_NATIVE_DISPATCH_FAILURE" || report["definite_native_dispatch_failures"] != 1 {
		t.Fatalf("recovery report did not distinguish definite failure from uncertainty: %v, %v", report, err)
	}
	var events int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE task_id=? AND kind='DIRECTIVE_FAILED_DEFINITE'`, task.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("definite failure event count = %d, %v", events, err)
	}
}
