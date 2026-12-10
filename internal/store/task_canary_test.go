package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestTaskCanaryReservationReplaysAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "canary.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("lab-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	first, err := s.ReserveTaskCanary("lab", "lab-coordinator", "stable-canary-request")
	if err != nil || !first.Fresh || first.Generation != 1 || first.TaskID == "" || first.MissionID == "" || first.AssignmentID == "" || first.OutboxID == "" {
		t.Fatalf("fresh task canary reservation = %+v, %v", first, err)
	}
	delivery, err := s.DirectiveStatus("lab", core.Assignment{ID: first.AssignmentID, TaskID: first.TaskID, SessionID: first.SessionID, Generation: first.Generation}, first.OutboxID)
	if err != nil || delivery["state"] != "PENDING" || delivery["session_id"] != first.SessionID {
		t.Fatalf("durable directive = %+v, %v", delivery, err)
	}
	if status, err := s.StatusForProject(first.TaskID, "lab"); err != nil || status["state"] != core.Assigned || status["version"] != 2 || status["generation"] != first.Generation {
		t.Fatalf("durable task claim = %+v, %v", status, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	first.Fresh = false
	replay, err := reopened.ReserveTaskCanary("lab", "lab-coordinator", "stable-canary-request")
	if err != nil || replay != first {
		t.Fatalf("restart replay = %+v, %v; want %+v", replay, err, first)
	}
	if err := reopened.EnrollSessionForProject("replacement-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReserveTaskCanary("lab", "replacement-coordinator", "stable-canary-request"); err == nil || !strings.Contains(err.Error(), "different coordinator") {
		t.Fatalf("changed binding = %v", err)
	}
	if err := reopened.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	replay, err = reopened.ReserveTaskCanary("lab", "lab-coordinator", "stable-canary-request")
	if err != nil || replay != first {
		t.Fatalf("paused replay = %+v, %v; want %+v", replay, err, first)
	}
	assertCanaryStateCounts(t, reopened, 1, 1, 1, 1, 1)
}

func TestCanaryCloseoutPreservesOtherMissionWork(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "canary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	r, err := s.ReserveTaskCanary("lab", "coordinator", "wake")
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := s.AdmitTaskForMission("lab", r.MissionID, "Retain added work", "TEST", core.RoleImplementation, []string{r.TaskID})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxSubmittedUnknown(r.OutboxID, "queue"); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteVerifiedTaskCanary("lab", "coordinator", "wake", r.TaskID, r.AssignmentID, r.OutboxID, "queue", "observed marker"); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.db.QueryRow("SELECT status FROM missions WHERE id=?", r.MissionID).Scan(&state); err != nil || state != core.MissionActive {
		t.Fatalf("canary closed an expanded mission: %s, %v", state, err)
	}
	result, err := s.StatusForProject(dependent.ID, "lab")
	if err != nil || result["state"] != core.Ready {
		t.Fatalf("canary failed to release the dependent: %+v, %v", result, err)
	}
}

func TestTaskCanaryReservationRejectsUnapprovedScopeAndRollsBackCapacityFailure(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "canary.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := s.RegisterProvisionalSession("lab-provisional", "lab", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("other-coordinator", "other"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("lab-worker", "lab", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []string{"unknown", "lab-provisional", "other-coordinator", "lab-worker"} {
		if _, err := s.ReserveTaskCanary("lab", denied, "test-canary"); err == nil {
			t.Fatalf("unauthorized session %q reserved a canary", denied)
		}
	}
	assertCanaryStateCounts(t, s, 0, 0, 0, 0, 0)
	if err := s.EnrollSessionForProject("lab-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("lab", "existing coordinator work", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := s.Claim(task.ID, "lab-coordinator", task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReserveTaskCanary("lab", "lab-coordinator", "test-canary"); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("expected a busy coordinator to reject the canary, got %v", err)
	}
	assertCanaryStateCounts(t, s, 1, 1, 1, 0, 0)
	if _, err := s.RecoverStaleAssignment("lab", task.ID, assignment.Generation, "fixture writer verified stopped"); err != nil {
		t.Fatal(err)
	}
	reservation, err := s.ReserveTaskCanary("lab", "lab-coordinator", "test-canary")
	if err != nil || !reservation.Fresh {
		t.Fatalf("rolled-back reservation consumed the request: %+v, %v", reservation, err)
	}
	assertCanaryStateCounts(t, s, 2, 2, 2, 1, 1)
}

func assertCanaryStateCounts(t *testing.T, s *Store, wantMissions, wantTasks, wantAssignments, wantDirectives, wantRequests int) {
	t.Helper()
	var missions, tasks, assignments, directives, requests int
	err := s.db.QueryRow(`SELECT
		(SELECT count(*) FROM missions),(SELECT count(*) FROM tasks),(SELECT count(*) FROM assignments),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE'),
		(SELECT count(*) FROM idempotency WHERE scope=?)`, taskCanaryScope+"lab").Scan(&missions, &tasks, &assignments, &directives, &requests)
	if err != nil || missions != wantMissions || tasks != wantTasks || assignments != wantAssignments || directives != wantDirectives || requests != wantRequests {
		t.Fatalf("missions/tasks/assignments/directives/requests = %d/%d/%d/%d/%d, %v; want %d/%d/%d/%d/%d",
			missions, tasks, assignments, directives, requests, err, wantMissions, wantTasks, wantAssignments, wantDirectives, wantRequests)
	}
}
