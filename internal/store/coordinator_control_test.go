package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorGrantChecksOpenMissionAndEnrollment(t *testing.T) {
	s := openCoordinatorFixture(t)
	mission, _ := coordinatorMissionFixture(t, s, "alpha", "alpha-coordinator")
	foreign, _ := coordinatorMissionFixture(t, s, "beta", "beta-coordinator")
	if grant, err := s.CoordinatorGrant("alpha"); err != nil || grant.Active || grant.Version != 0 {
		t.Fatalf("expected no grant initially: %+v, %v", grant, err)
	}
	if _, _, err := s.RegisterProvisionalSession("provisional-coordinator", "gamma", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	provisionalMission, _, err := s.AdmitProjectTask("gamma", "bounded task", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorGrant("gamma", provisionalMission.MissionID, "provisional-coordinator", 0, 2); err == nil {
		t.Fatal("granted control to a provisional coordinator")
	}
	if _, err := s.IssueCoordinatorGrant("alpha", foreign.MissionID, "alpha-coordinator", 0, 2); err == nil {
		t.Fatal("granted control of a foreign mission")
	}
	if _, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "beta-coordinator", 0, 2); err == nil {
		t.Fatal("granted control to a foreign coordinator")
	}
	if err := s.EnrollSessionForProjectRole("alpha-worker", "alpha", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "alpha-worker", 0, 2); err == nil {
		t.Fatal("granted control to an enrolled worker")
	}
	first, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "alpha-coordinator", 0, 2)
	if err != nil || !first.Active || first.Version != 1 || first.MaxConcurrency != 2 {
		t.Fatalf("initial grant = %+v, %v", first, err)
	}
	if _, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "alpha-coordinator", 0, 2); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale grant issue = %v", err)
	}
	second, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "alpha-coordinator", 1, 3)
	if err != nil || second.Version != 2 || second.MaxConcurrency != 3 {
		t.Fatalf("replacement grant = %+v, %v", second, err)
	}
	if err := s.ValidateCoordinatorGrant(first); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("the displaced launch still has authority: %v", err)
	}
	if err := s.ValidateCoordinatorGrant(second); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE missions SET status='COMPLETED' WHERE id=?`, mission.MissionID); err != nil {
		t.Fatal(err)
	}
	if err := s.ValidateCoordinatorGrant(second); err != nil {
		t.Fatalf("a current terminal grant could not establish discovery: %v", err)
	}
	if _, err := s.CoordinatorAdmitTask(second, "closed-mission", "fixture work", "CANARY", core.RoleImplementation, nil); err == nil {
		t.Fatal("a closed mission retained coordinator mutation authority")
	}
	if _, err := s.RevokeCoordinatorGrant("alpha", 1); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale revoke = %v", err)
	}
	if revoked, err := s.RevokeCoordinatorGrant("alpha", 2); err != nil || revoked.Active || revoked.Version != 3 {
		t.Fatalf("revoke after mission closure = %+v, %v", revoked, err)
	}
}

func TestCoordinatorTaskAdmissionIsScopedDurableAndIdempotent(t *testing.T) {
	s := openCoordinatorFixture(t)
	mission, prerequisite := coordinatorMissionFixture(t, s, "alpha", "alpha-coordinator")
	foreign, foreignTask := coordinatorMissionFixture(t, s, "beta", "beta-coordinator")
	_, secondPrerequisite, err := s.AdmitTaskForMission("alpha", mission.MissionID, "another prerequisite", "CANARY", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "alpha-coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	objective := "bounded delegated work"
	admitted, err := s.CoordinatorAdmitTask(grant, "admit-1", objective, "REVIEW", "worker", []string{prerequisite.ID, secondPrerequisite.ID})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.CoordinatorAdmitTask(grant, "admit-1", objective, "REVIEW", core.RoleImplementation, []string{secondPrerequisite.ID, prerequisite.ID})
	if err != nil || !reflect.DeepEqual(replay, admitted) {
		t.Fatalf("canonical replay = %+v, %v, want %+v", replay, err, admitted)
	}
	if _, err := s.CoordinatorAdmitTask(grant, "admit-1", "changed work", "REVIEW", core.RoleImplementation, admitted.Dependencies); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("mutated replay = %v", err)
	}
	if _, err := s.CoordinatorAdmitTask(grant, "foreign-dependency", objective, "REVIEW", core.RoleImplementation, []string{foreignTask.ID}); err == nil {
		t.Fatal("accepted a cross-project prerequisite")
	}
	altered := grant
	altered.MissionID = foreign.MissionID
	if _, err := s.CoordinatorAdmitTask(altered, "altered-binding", objective, "REVIEW", core.RoleImplementation, nil); err == nil {
		t.Fatal("accepted altered mission binding")
	}
	if _, err := s.CoordinatorAdmitTask(grant, "bad-role", objective, "REVIEW", core.RoleCoordinator, nil); err == nil {
		t.Fatal("coordinator-only role was accepted for a delegated task")
	}
	var stored core.Task
	if err := s.db.QueryRow(`SELECT id,mission_id,objective,state,version,required_gate,required_role FROM tasks WHERE id=?`, admitted.ID).
		Scan(&stored.ID, &stored.MissionID, &stored.Objective, &stored.State, &stored.Version, &stored.RequiredGate, &stored.RequiredRole); err != nil {
		t.Fatal(err)
	}
	rows, err := taskPrerequisites(s.db, admitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, dependency := range rows {
		stored.Dependencies = append(stored.Dependencies, dependency.TaskID)
	}
	if !reflect.DeepEqual(stored, admitted) || stored.MissionID != mission.MissionID || stored.State != core.Pending ||
		stored.Version != 1 || stored.Objective != objective || stored.RequiredGate != "REVIEW" ||
		stored.RequiredRole != core.RoleImplementation || !slices.IsSorted(stored.Dependencies) || len(stored.Dependencies) != 2 {
		t.Fatalf("incorrect persisted task: %+v", stored)
	}
	if err := s.RetireSession("alpha", "alpha-coordinator"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAdmitTask(grant, "retired", objective, "REVIEW", core.RoleImplementation, nil); err == nil {
		t.Fatal("retired session retained write authority")
	}
	revoked, err := s.CoordinatorGrant("alpha")
	if err != nil || revoked.Active || revoked.Version <= grant.Version {
		t.Fatalf("retirement did not revoke the existing grant: %v, %v", revoked, err)
	}
	if _, err := s.CoordinatorAdmitTask(grant, "admit-1", objective, "REVIEW", core.RoleImplementation, admitted.Dependencies); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked grant replay returned an active response: %v", err)
	}
	if err := s.EnrollSessionForProject("alpha-replacement", "alpha"); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.IssueCoordinatorGrant("alpha", mission.MissionID, "alpha-replacement", revoked.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	replay, err = s.CoordinatorAdmitTask(replacement, "admit-1", objective, "REVIEW", core.RoleImplementation, admitted.Dependencies)
	if err != nil || !reflect.DeepEqual(replay, admitted) {
		t.Fatalf("authorized replacement replay = %+v, %v, want %+v", replay, err, admitted)
	}
	if _, err := s.CoordinatorAdmitTask(replacement, "admit-1", "changed work", "REVIEW", core.RoleImplementation, admitted.Dependencies); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("mutated replay after replacement = %v", err)
	}
	var tasks, outbox, admissions int
	if err := s.db.QueryRow(`SELECT
		(SELECT count(*) FROM tasks WHERE mission_id=?),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE'),
		(SELECT count(*) FROM events WHERE kind='TASK_ADMITTED' AND task_id=?)`, mission.MissionID, admitted.ID).
		Scan(&tasks, &outbox, &admissions); err != nil || tasks != 3 || outbox != 0 || admissions != 1 {
		t.Fatalf("unexpected task/outbox/event counts: %d/%d/%d, %v", tasks, outbox, admissions, err)
	}
}

func openCoordinatorFixture(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "coordinator.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func coordinatorMissionFixture(t *testing.T, s *Store, projectID, sessionID string) (core.Mission, core.Task) {
	t.Helper()
	if err := s.EnrollSessionForProject(sessionID, projectID); err != nil {
		t.Fatal(err)
	}
	m, task, err := s.AdmitProjectTask(projectID, "fixture mission objective", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	return m, task
}
