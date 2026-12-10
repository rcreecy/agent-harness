package store

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorInitializationGatesPlanningAndReplaysOnce(t *testing.T) {
	s := openCoordinatorFixture(t)
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorInitializationGrant("lab", "coordinator", 0, 2)
	if err != nil || !grant.Active || !grant.InitializeMission || grant.MissionID == "" || grant.CodexExecutable != "" {
		t.Fatalf("initialization grant = %+v, %v", grant, err)
	}
	if err := s.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("pending slot could not establish coordinator context: %v", err)
	}
	gitFixture, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorWorkspaceCleanupGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, gitFixture); err == nil {
		t.Fatal("cleanup-only grant displaced pending initialization")
	}
	if current, err := s.CoordinatorGrant(grant.ProjectID); err != nil || current != grant {
		t.Fatalf("refused cleanup changed the initialization grant: %+v, %v", current, err)
	}
	if pending, err := s.CoordinatorInitializationPending(grant); err != nil || !pending {
		t.Fatalf("pending initialization = %t, %v", pending, err)
	}
	view, err := s.ProjectSnapshot(grant.ProjectID)
	if err != nil || len(view.Missions.Items) != 1 || view.Missions.Items[0].Status != missionPendingInitialization || view.Missions.Items[0].Objective != "" {
		t.Fatalf("reserved mission visibility = %+v, %v", view.Missions, err)
	}
	if _, err := s.CoordinatorAdmitTask(grant, "too-early", "fixture work", "CANARY", core.RoleImplementation, nil); err == nil {
		t.Fatal("pending mission admitted a delegated task")
	}
	if err := checkCoordinatorDispatchFixture(t, s, grant, ""); err == nil {
		t.Fatal("pending mission authorized a native dispatch decision")
	}
	if _, _, err := s.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "fixture work", "CANARY", core.RoleImplementation, nil); err == nil {
		t.Fatal("pending slot admitted a task through the legacy entry point")
	}
	for _, invalid := range []string{"  ", "embedded\u0000control", strings.Repeat("文", maxMissionObjectiveCharacters+1)} {
		if _, err := s.CoordinatorInitializeMission(grant, "invalid", invalid); err == nil {
			t.Fatal("invalid objective initialized the mission")
		}
	}
	objective := "Release the isolated fixture.\nVerify the coordinator workflow."
	result, err := s.CoordinatorInitializeMission(grant, "initialize", objective)
	want := map[string]any{"project_id": "lab", "mission_id": grant.MissionID, "objective": objective, "state": core.MissionActive, "version": 2}
	if err != nil || !reflect.DeepEqual(result, want) {
		t.Fatalf("mission initialization = %+v, %v; want %+v", result, err, want)
	}
	if replay, err := s.CoordinatorInitializeMission(grant, "initialize", objective); err != nil || !reflect.DeepEqual(replay, result) {
		t.Fatalf("exact replay = %+v, %v", replay, err)
	}
	if _, err := s.CoordinatorInitializeMission(grant, "initialize", "amended objective"); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("mutated replay = %v", err)
	}
	if _, err := s.CoordinatorInitializeMission(grant, "amend", "amended objective"); err == nil {
		t.Fatal("a different request rewrote the objective")
	}
	if pending, err := s.CoordinatorInitializationPending(grant); err != nil || pending {
		t.Fatalf("initialized mission was still pending: %t, %v", pending, err)
	}
	if err := s.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("unchanged grant could not manage the initialized mission: %v", err)
	}
	if task, err := s.CoordinatorAdmitTask(grant, "after-init", "fixture work", "CANARY", core.RoleImplementation, nil); err != nil || task.MissionID != grant.MissionID {
		t.Fatalf("post-initialization planning = %+v, %v", task, err)
	}
	var storedObjective, storedState string
	var version, events, claims, directives int
	if err := s.db.QueryRow(`SELECT objective,status,version,
		(SELECT count(*) FROM events WHERE kind='MISSION_INITIALIZED'),
		(SELECT count(*) FROM assignments),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE') FROM missions WHERE id=?`, grant.MissionID).
		Scan(&storedObjective, &storedState, &version, &events, &claims, &directives); err != nil || storedObjective != objective ||
		storedState != core.MissionActive || version != 2 || events != 1 || claims != 0 || directives != 0 {
		t.Fatalf("stored initialization = %q/%s/%d/%d/%d/%d, %v", storedObjective, storedState, version, events, claims, directives, err)
	}
}

func TestCoordinatorInitializationScopeReplacementAndAuditRollback(t *testing.T) {
	s := openCoordinatorFixture(t)
	if err := s.EnrollSessionForProject("other-coordinator", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorInitializationGrant("lab", "other-coordinator", 0, 2); err == nil {
		t.Fatal("a foreign coordinator reserved a mission slot")
	}
	var count int
	if err := s.db.QueryRow(`SELECT count(*) FROM missions`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("denied grant left a mission slot: %d, %v", count, err)
	}
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	first, err := s.IssueCoordinatorInitializationGrant("lab", "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RetireSession("lab", "coordinator"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("replacement", "lab"); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.IssueCoordinatorInitializationGrant("lab", "replacement", first.Version+1, 2)
	if err != nil || replacement.MissionID != first.MissionID || replacement.Version != first.Version+2 {
		t.Fatalf("pending slot replacement = %+v, %v", replacement, err)
	}
	if _, err := s.CoordinatorInitializeMission(first, "replace", "stale authority"); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale coordinator initialized the slot: %v", err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_initializer_audit_failure BEFORE INSERT ON events
		WHEN NEW.kind='MISSION_INITIALIZED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorInitializeMission(replacement, "replace", "operator goal"); err == nil {
		t.Fatal("mission initialized without its audit record")
	}
	var status, objective string
	if err := s.db.QueryRow(`SELECT status,objective,(SELECT count(*) FROM missions)
		FROM missions WHERE id=?`, first.MissionID).Scan(&status, &objective, &count); err != nil ||
		status != missionPendingInitialization || objective != "" || count != 1 {
		t.Fatalf("failed command changed the reserved slot: %s/%q/%d, %v", status, objective, count, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fixture_initializer_audit_failure`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorInitializeMission(replacement, "replace", "operator goal"); err != nil {
		t.Fatalf("failed initialization consumed the request key: %v", err)
	}
}
