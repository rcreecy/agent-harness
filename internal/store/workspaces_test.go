package store

import (
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorWorkspaceInventorySurvivesMissionCompletion(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "workspaces.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const project, coordinator = "project", "coordinator"
	mission, _, err := db.AdmitProjectTask(project, "first mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := db.AdmitProjectTask(project, "unrelated mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole(coordinator, project, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(project, mission.MissionID, coordinator, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.Repeat("a", 40)
	w, err := db.ReserveWorktree(project, mission.MissionID, "", "repo", "pool", base, "first")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := db.ReserveWorktree(project, other.MissionID, "", "repo", "pool", base, "second")
	if err != nil {
		t.Fatal(err)
	}
	if current, obligation, _, err := db.CoordinatorWorkspaceCleanup(grant, w.ID); err != nil || current != w || obligation != "" {
		t.Fatalf("exact workspace lookup failed: %+v, %v", current, err)
	}
	if _, _, _, err := db.CoordinatorWorkspaceCleanup(grant, foreign.ID); err == nil {
		t.Fatal("workspace lookup crossed the mission boundary")
	}
	if _, err := db.db.Exec(`UPDATE missions SET status=? WHERE id=?`, core.MissionCompleted, mission.MissionID); err != nil {
		t.Fatal(err)
	}
	if items, truncated, err := db.CoordinatorWorkspaces(grant); err != nil || truncated || len(items) != 1 || items[0].ID != w.ID {
		t.Fatalf("completed mission workspace obligations: %+v, %t, %v", items, truncated, err)
	}
	grant.Version++
	if _, _, _, err := db.CoordinatorWorkspaceCleanup(grant, w.ID); err == nil {
		t.Fatal("stale or forged grant read an exact workspace")
	}
	if _, _, err := db.CoordinatorWorkspaces(grant); err == nil {
		t.Fatal("stale or forged grant read workspace inventory")
	}
}
