package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"agent-harness/internal/core"
)

func TestCanaryCapacityRejectionRollsBackAdmission(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateCanary("lab", "coordinator"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateCanary("lab", "coordinator"); !errors.Is(err, errAssignmentCapacity) {
		t.Fatalf("expected capacity rejection, got %v", err)
	}
	snapshot, err := s.ProjectSnapshot("lab")
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Missions.Items) != 1 || len(snapshot.Tasks.Items) != 1 {
		t.Fatalf("rejected canary left an orphan mission or task: %v", snapshot.TaskStates)
	}
}

func TestNativeContinuationDoesNotReplayAdvisoryDecision(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, waiting, err := s.AdmitProjectTaskForRole("lab", "reviewer unavailable", "REVIEW", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("approved", "lab"); err != nil {
		t.Fatal(err)
	}
	advice, err := s.ContinueMission("lab", m.MissionID, "same-request")
	if err != nil || advice["task_id"] != waiting.ID {
		t.Fatalf("expected advisory candidate: %v, %v", advice, err)
	}
	_, runnable, err := s.AdmitTaskForMission("lab", m.MissionID, "local check", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	native, err := s.ContinueNativeMission("lab", m.MissionID, "same-request", "approved")
	if err != nil || native["task_id"] != runnable.ID {
		t.Fatalf("advisory result leaked into native decision: %v, %v", native, err)
	}
	if _, err := s.ContinueNativeMission("lab", m.MissionID, "same-request", "replacement"); err == nil {
		t.Fatal("different coordinator accepted a bound native replay")
	}
}

func TestAssignmentCapacityEnforcesSessionProjectAndInstanceLimits(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "capacity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := claimCapacityFixture(t, s, "alpha", "alpha-1")
	assertCapacity(t, s, "alpha", "alpha-1", 1, 2, errAssignmentCapacity)
	assertCapacity(t, s, "alpha", "alpha-2", 1, 2, nil)
	claimCapacityFixture(t, s, "alpha", "alpha-2")
	assertCapacity(t, s, "alpha", "alpha-3", 2, 2, errAssignmentCapacity)
	claimCapacityFixture(t, s, "beta", "beta-1")
	assertCapacity(t, s, "gamma", "gamma-1", 0, 1, nil)
	claimCapacityFixture(t, s, "beta", "beta-2")
	assertCapacity(t, s, "gamma", "gamma-1", 0, 0, errAssignmentCapacity)
	if _, err := s.db.Exec(`UPDATE assignments SET state='HANDOFF' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	assertCapacity(t, s, "gamma", "gamma-1", 0, 0, errAssignmentCapacity)
	if _, err := s.db.Exec(`UPDATE assignments SET state='QUARANTINED' WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	assertCapacity(t, s, "alpha", "alpha-1", 1, 2, nil)
	assertCapacity(t, s, "gamma", "gamma-1", 0, 1, nil)
}

func TestProjectConcurrencyIsVersionedAndLoweringPreservesOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capacity.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defaultPolicy := map[string]int{"limit": 2, "version": 1, "instance_limit": 4}
	if policy, err := s.ProjectConcurrency("alpha"); err != nil || !reflect.DeepEqual(policy, defaultPolicy) {
		t.Fatalf("default policy = %+v, %v", policy, err)
	}
	if policy, err := s.SetProjectConcurrency("alpha", 1, 4); err != nil || policy["limit"] != 4 || policy["version"] != 2 {
		t.Fatalf("expanded policy = %+v, %v", policy, err)
	}
	if policy, err := s.SetProjectConcurrency("alpha", 2, 4); err != nil || policy["version"] != 2 {
		t.Fatalf("unchanged policy modified the version: %+v, %v", policy, err)
	}
	if _, err := s.SetProjectConcurrency("alpha", 1, 1); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("expected a stale version rejection, got %v", err)
	}
	for _, limit := range []int{0, 5} {
		if _, err := s.SetProjectConcurrency("alpha", 2, limit); err == nil {
			t.Fatalf("accepted invalid concurrency %d", limit)
		}
	}
	claimCapacityFixture(t, s, "alpha", "alpha-1")
	claimCapacityFixture(t, s, "alpha", "alpha-2")
	claimCapacityFixture(t, s, "alpha", "alpha-3")
	assertCapacity(t, s, "alpha", "alpha-4", 3, 4, nil)
	if policy, err := s.SetProjectConcurrency("alpha", 2, 1); err != nil || policy["limit"] != 1 || policy["version"] != 3 {
		t.Fatalf("reduced policy = %+v, %v", policy, err)
	}
	assertCapacity(t, s, "alpha", "alpha-4", 3, 1, errAssignmentCapacity)
	assertCapacity(t, s, "beta", "beta-1", 0, 1, nil)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if policy, err := reopened.ProjectConcurrency("alpha"); err != nil || policy["limit"] != 1 || policy["version"] != 3 {
		t.Fatalf("restart policy = %+v, %v", policy, err)
	}
	if policy, err := reopened.ProjectConcurrency("beta"); err != nil || !reflect.DeepEqual(policy, defaultPolicy) {
		t.Fatalf("alpha policy affected beta: %+v, %v", policy, err)
	}
}

func TestAssignmentCapacityFailsClosedWithCorruptProjectPolicy(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "capacity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,'2:5')`, projectConcurrencyKey+"alpha"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ProjectConcurrency("alpha"); err == nil {
		t.Fatal("unreadable policy returned a usable cap")
	}
	if _, err := s.SetProjectConcurrency("alpha", 2, 1); err == nil {
		t.Fatal("unreadable policy was silently overwritten")
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	capacityErr := requireAssignmentCapacity(tx, "alpha", "alpha-1")
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if capacityErr == nil || errors.Is(capacityErr, errAssignmentCapacity) {
		t.Fatalf("capacity granted or misclassified corrupt policy: %v", capacityErr)
	}
	assertCapacity(t, s, "beta", "beta-1", 0, 2, nil)
}

func claimCapacityFixture(t *testing.T, s *Store, projectID, sessionID string) core.Assignment {
	t.Helper()
	if err := s.EnrollSessionForProjectRole(sessionID, projectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTaskForRole(projectID, "bounded capacity fixture", "CANARY", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(task.ID, sessionID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func assertCapacity(t *testing.T, s *Store, projectID, sessionID string, wantActive, wantLimit int, wantErr error) {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	active, limit, err := assignmentCapacity(tx, projectID)
	if err != nil || active != wantActive || limit != wantLimit {
		t.Fatalf("%s capacity = %d/%d, %v, want %d/%d", projectID, active, limit, err, wantActive, wantLimit)
	}
	if err := requireAssignmentCapacity(tx, projectID, sessionID); !errors.Is(err, wantErr) {
		t.Fatalf("capacity check for %s = %v, want %v", sessionID, err, wantErr)
	}
}
