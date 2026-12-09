package store

import (
	"errors"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorMissionPauseFencesDispatchAndKeepsOwnership(t *testing.T) {
	f := newDirectiveRetryFixture(t, false)
	f.recordFailure(t)
	s, grant := f.db, f.grant
	_, ready, err := s.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "future work", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	peerMission, peer, err := s.AdmitProjectTask(grant.ProjectID, "independent mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorSetMissionPaused(grant, 1, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorSetMissionPaused(grant, 1, false); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale resume = %v", err)
	}
	if err := s.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("paused mission lost its coordinator binding: %v", err)
	}
	if result, err := s.ContinueDelegatedNativeMission(grant, "paused-pass"); err != nil || result["action"] != "WAIT" || result["mission_state"] != core.MissionPaused {
		t.Fatalf("paused continuation = %+v, %v", result, err)
	}
	if tasks, err := s.ReadyTasks(grant.ProjectID, 10); err != nil || len(tasks) != 1 || tasks[0].ID != peer.ID {
		t.Fatalf("ready work became cross-mission or stranded: %+v, %v", tasks, err)
	}
	if tasks, err := s.ReadyNativeTasks(grant.ProjectID, "", "", grant.SessionID, 10); err != nil || len(tasks) != 1 || tasks[0].MissionID != peerMission.MissionID {
		t.Fatalf("native ready work was not scoped to unpaused missions: %+v, %v", tasks, err)
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(ready.ID, "fixture", grant.ProjectID, ready.Version, "blocked-native"); !errors.Is(err, errMissionPaused) {
		t.Fatalf("native claim during pause = %v", err)
	}
	if err := s.EnrollSessionForProjectRole("cooperative-reviewer", grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClaimIdempotentForProject(ready.ID, grant.ProjectID, "cooperative-reviewer", ready.Version, "blocked-claim"); !errors.Is(err, errMissionPaused) {
		t.Fatalf("cooperative claim during pause = %v", err)
	}
	if _, err := s.CoordinatorBlockTask(grant, ready.ID, ready.Version, "FIXTURE", "await fixture", "fixture available"); err != nil {
		t.Fatalf("paused mission could not plan a task hold: %v", err)
	}
	if _, err := s.CoordinatorUnblockTask(grant, ready.ID, ready.Version+1, "fixture available"); err != nil {
		t.Fatalf("paused mission could not resolve a task hold: %v", err)
	}
	if _, err := f.reserve("not-until-resume"); !errors.Is(err, errMissionPaused) {
		t.Fatalf("native retry during pause = %v", err)
	}
	if state, err := s.AssignmentTaskState(grant.ProjectID, f.assignment); err != nil || state != core.Assigned {
		t.Fatalf("pause changed current ownership: %s, %v", state, err)
	}
	if result, err := s.CoordinatorSetMissionPaused(grant, 2, false); err != nil || result["state"] != core.MissionActive || result["version"] != 3 {
		t.Fatalf("resume = %+v, %v", result, err)
	}
	if err := s.CheckMissionDispatchEpoch(grant.ProjectID, grant.MissionID, 0); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("pre-pause continuation decision survived resume: %v", err)
	}
	if retry, err := f.reserve("not-until-resume"); err != nil || !retry.Fresh {
		t.Fatalf("resume did not preserve the original retry budget: %+v, %v", retry, err)
	}
}
