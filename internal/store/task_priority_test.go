package store

import (
	"errors"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
)

func TestTaskPriorityUpdatesNativeSelectionAndFencesOldClaim(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mission, _, err := db.AdmitProjectTask("lab", "baseline task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, task, err := db.AdmitTaskForMission("lab", mission.MissionID, "urgent task", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetTaskPriority("foreign", task.ID, 1, 5); err == nil {
		t.Fatal("changed priority in another project")
	}
	updated, err := db.SetTaskPriority("lab", task.ID, 1, 5)
	if err != nil || updated["version"] != 2 {
		t.Fatalf("priority change failed: %v, %v", updated, err)
	}
	if _, err := db.SetTaskPriority("lab", task.ID, 1, 0); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale priority call received %v", err)
	}
	selected, err := db.ReadyNativeTasks("lab", mission.MissionID, "", "coordinator", 1)
	if err != nil || len(selected) != 1 || selected[0].ID != task.ID || selected[0].Priority != 5 {
		t.Fatalf("native selection ignored priority: %v, %v", selected, err)
	}
	if _, err := db.Claim(task.ID, "coordinator", 1); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("unexpected stale claim result: %v", err)
	}
	if _, err := db.Claim(task.ID, "coordinator", 2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetTaskPriority("lab", task.ID, 3, 1); err == nil {
		t.Fatal("priority unexpectedly rewrote active work")
	}
}
