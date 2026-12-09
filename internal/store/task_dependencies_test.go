package store

import (
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
)

func TestTaskPrerequisitesGateClaimsAndReleaseAfterLastAcceptance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	m, first, err := s.AdmitProjectTask("lab", "first branch", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := s.AdmitTaskForMission("lab", m.MissionID, "second branch", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := s.AdmitTaskForMission("lab", m.MissionID, "integrate both branches", "TEST", core.RoleCoordinator, []string{first.ID, second.ID})
	if err != nil || dependent.State != core.Pending {
		t.Fatalf("dependent admission = %#v, %v", dependent, err)
	}
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(dependent.ID, "coordinator", 1); err == nil {
		t.Fatal("pending dependency allowed a direct claim")
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(dependent.ID, "coordinator", "lab", 1, "pending-native"); err == nil {
		t.Fatal("pending dependency allowed native dispatch")
	}
	ready, err := s.ReadyTasksForMission("lab", m.MissionID, 10)
	if err != nil || len(ready) != 2 {
		t.Fatalf("independent tasks should remain ready: %v, %v", ready, err)
	}
	accept := func(task core.Task) {
		t.Helper()
		assignment, err := s.Claim(task.ID, "coordinator", 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Checkpoint(assignment, "{}"); err != nil {
			t.Fatal(err)
		}
		evidence, err := s.SubmitEvidence(assignment, "TEST", "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Accept(assignment, evidence); err != nil {
			t.Fatal(err)
		}
	}
	accept(first)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	status, err := s.StatusForProject(dependent.ID, "lab")
	if err != nil || status["state"] != core.Pending || len(status["prerequisites"].([]taskPrerequisite)) != 2 {
		t.Fatalf("incomplete prerequisites were not durable: %v, %v", status, err)
	}
	accept(second)
	status, err = s.StatusForProject(dependent.ID, "lab")
	if err != nil || status["state"] != core.Ready || status["version"] != 2 {
		t.Fatalf("last acceptance did not release dependent: %v, %v", status, err)
	}
	decision, err := s.ContinueMission("lab", m.MissionID, "after-prerequisites")
	if err != nil || decision["action"] != "DISPATCH" || decision["task_id"] != dependent.ID {
		t.Fatalf("eligible successor not selected: %v, %v", decision, err)
	}
}

func TestTaskAdmissionRejectsInvalidPrerequisitesWithoutWriting(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, predecessor, err := s.AdmitProjectTask("lab", "predecessor", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := s.AdmitProjectTask("other", "foreign", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	for _, deps := range [][]string{
		{"missing"}, {foreign.ID}, {predecessor.ID, predecessor.ID}, {"new-task"},
	} {
		task := core.Task{ID: "new-task", MissionID: m.MissionID, Objective: "dependent", RequiredGate: "TEST", Version: 1, Dependencies: deps}
		if err := s.Admit(m, task); err == nil {
			t.Errorf("accepted invalid prerequisites %q", deps)
		}
	}
	ready, err := s.ReadyTasksForMission("lab", m.MissionID, 10)
	if err != nil || len(ready) != 1 || ready[0].ID != predecessor.ID {
		t.Fatalf("invalid admission changed ready work: %v, %v", ready, err)
	}
}

func TestBlockedBranchDoesNotPreventIndependentMissionDecision(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m, blocked, err := s.AdmitProjectTask("lab", "blocked prerequisite", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET state='BLOCKED' WHERE id=?`, blocked.ID); err != nil {
		t.Fatal(err)
	}
	decision, err := s.ContinueMission("lab", m.MissionID, "only-blocker")
	if err != nil || decision["action"] != "BLOCK" {
		t.Fatalf("expected blocked decision: %v, %v", decision, err)
	}
	_, _, err = s.AdmitTaskForMission("lab", m.MissionID, "wait for blocked branch", "TEST", core.RoleCoordinator, []string{blocked.ID})
	if err != nil {
		t.Fatal(err)
	}
	_, ready, err := s.AdmitTaskForMission("lab", m.MissionID, "independent task", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	decision, err = s.ContinueMission("lab", m.MissionID, "ready-peer")
	if err != nil || decision["action"] != "DISPATCH" || decision["task_id"] != ready.ID || decision["mission_state"] != core.MissionActive {
		t.Fatalf("independent branch did not progress: %v, %v", decision, err)
	}
}
