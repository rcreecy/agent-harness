package store

import (
	"errors"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
)

func TestSessionAuthorityRetirementRevokesGrantWithoutTouchingOwnership(t *testing.T) {
	s, grant, task := sessionAuthorityFixture(t)
	assignment, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, grant.SessionID, grant.ProjectID, task.Version, "fixture-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole(grant.SessionID, "other", core.RoleImplementation); err == nil {
		t.Fatal("a foreign project rebound the current coordinator")
	}
	if err := s.RetireSession("other", grant.SessionID); err == nil {
		t.Fatal("a foreign project retired the current coordinator")
	}
	if err := s.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("foreign calls changed the current grant: %v", err)
	}
	if err := s.RetireSession(grant.ProjectID, grant.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole(grant.SessionID, "other", core.RoleCoordinator); err == nil {
		t.Fatal("a foreign project rebound the retired coordinator")
	}
	var taskState, taskOwner, assignmentState, outboxState string
	var taskGeneration int
	if err := s.db.QueryRow(`SELECT t.state,t.generation,a.session_id,a.state,o.state
		FROM tasks t JOIN assignments a ON a.task_id=t.id JOIN outbox o ON o.id=? WHERE a.id=? AND t.id=?`,
		outboxID, assignment.ID, task.ID).Scan(&taskState, &taskGeneration, &taskOwner, &assignmentState, &outboxState); err != nil ||
		taskState != core.Assigned || taskGeneration != assignment.Generation || taskOwner != grant.SessionID ||
		assignmentState != "CLAIMED" || outboxState != "PENDING" {
		t.Fatalf("retirement altered ownership or native intent: %s/%d/%s/%s/%s, %v", taskState, taskGeneration, taskOwner, assignmentState, outboxState, err)
	}
	if err := s.EnrollSessionForProject(grant.SessionID, grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	assertGrantRemainsRevoked(t, s, grant)
}

func TestSessionAuthorityDowngradeCannotReviveGrantOnReenrollment(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	if err := s.EnrollSessionForProject(grant.SessionID, grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	if current, err := s.CoordinatorGrant(grant.ProjectID); err != nil || current != grant {
		t.Fatalf("identical enrollment changed the grant: %+v, %v", current, err)
	}
	if err := s.EnrollSessionForProjectRole(grant.SessionID, grant.ProjectID, "worker"); err != nil {
		t.Fatal(err)
	}
	if role, err := s.SessionRole(grant.ProjectID, grant.SessionID); err != nil || role != core.RoleImplementation {
		t.Fatalf("downgrade role = %s, %v", role, err)
	}
	if err := s.EnrollSessionForProject(grant.SessionID, grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	assertGrantRemainsRevoked(t, s, grant)
}

func TestSessionAuthorityAndGrantRollBackTogether(t *testing.T) {
	for _, operation := range []string{"retire", "downgrade"} {
		t.Run(operation, func(t *testing.T) {
			s, grant, _ := sessionAuthorityFixture(t)
			if operation == "retire" {
				// Retirement updates the session first. A later grant write
				// failure must roll the retirement back.
				if _, err := s.db.Exec(`CREATE TRIGGER fixture_grant_failure BEFORE UPDATE ON runtime_state
					WHEN OLD.key LIKE 'coordinator_grant/%' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
					t.Fatal(err)
				}
				if err := s.RetireSession(grant.ProjectID, grant.SessionID); err == nil {
					t.Fatal("retirement survived an aborted grant write")
				}
			} else {
				// Downgrade updates the grant first. A later session write
				// failure must roll the revocation back.
				if _, err := s.db.Exec(`CREATE TRIGGER fixture_role_failure BEFORE UPDATE ON sessions
					BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
					t.Fatal(err)
				}
				if err := s.EnrollSessionForProjectRole(grant.SessionID, grant.ProjectID, core.RoleImplementation); err == nil {
					t.Fatal("downgrade survived an aborted session write")
				}
			}
			if err := s.ValidateCoordinatorGrant(grant); err != nil {
				t.Fatalf("failed operation altered session authority: %v", err)
			}
			var events int
			if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='COORDINATOR_GRANT_REVOKED'`).Scan(&events); err != nil || events != 0 {
				t.Fatalf("failed operation recorded a successful revocation: %d, %v", events, err)
			}
		})
	}
}

func sessionAuthorityFixture(t *testing.T) (*Store, CoordinatorGrant, core.Task) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "session-authority.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.EnrollSessionForProject("lab-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, task, err := s.AdmitProjectTask("lab", "bounded authority fixture", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorGrant("lab", mission.MissionID, "lab-coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	return s, grant, task
}

func assertGrantRemainsRevoked(t *testing.T, s *Store, previous CoordinatorGrant) {
	t.Helper()
	grant, err := s.CoordinatorGrant(previous.ProjectID)
	if err != nil || grant.Active || grant.Version != previous.Version+1 || grant.SessionID != previous.SessionID {
		t.Fatalf("re-enrollment changed the revoked grant: %+v, %v", grant, err)
	}
	if err := s.ValidateCoordinatorGrant(previous); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("old authority remained valid after enrollment: %v", err)
	}
	if err := s.ValidateCoordinatorGrant(grant); err == nil {
		t.Fatal("the inactive grant acquired authority")
	}
}
