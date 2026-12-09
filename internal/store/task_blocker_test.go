package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestTaskBlockerPersistsAndRechecksPrerequisites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blockers.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mission, dependency, err := s.AdmitProjectTask("alpha", "bounded prerequisite", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitTaskForMission("alpha", mission.MissionID, "dependent work", "CANARY", core.RoleCoordinator, []string{dependency.ID})
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := s.BlockTask("alpha", task.ID, 1, "DEPENDENCY", "external fixture pending", "operator verifies availability")
	if err != nil || blocked["previous_state"] != core.Pending || blocked["state"] != core.Blocked || blocked["version"] != 2 || blocked["generation"] != 0 {
		t.Fatalf("block result = %+v, %v", blocked, err)
	}
	readOnly, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	persisted, readErr := readTaskBlocker(readOnly.db, task.ID)
	if err := readOnly.Close(); err != nil {
		t.Fatal(err)
	}
	if readErr != nil || persisted == nil || *persisted != blocked["blocker"] || persisted.UnblockCondition != "operator verifies availability" {
		t.Fatalf("blocked metadata after reopen = %+v, %v", persisted, readErr)
	}
	pending, err := s.UnblockTask("alpha", task.ID, 2, "external fixture available")
	if err != nil || pending["state"] != core.Pending || pending["version"] != 3 || pending["generation"] != 0 {
		t.Fatalf("unblock with unmet prerequisite = %+v, %v", pending, err)
	}
	if _, err := s.BlockTask("alpha", task.ID, 3, "MANUAL_HOLD", "controlled fixture", "operator verifies recovery"); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("alpha-coordinator", "alpha"); err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(dependency.ID, "alpha-coordinator", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(a, "fixture handoff"); err != nil {
		t.Fatal(err)
	}
	evidence, err := s.SubmitEvidence(a, "CANARY", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	if status, err := s.StatusForProject(task.ID, "alpha"); err != nil || status["state"] != core.Blocked || status["version"] != 4 {
		t.Fatalf("prerequisite acceptance cleared an operator hold: %+v, %v", status, err)
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	ready, err := s.UnblockTask("alpha", task.ID, 4, "operator observed recovery")
	if err != nil || ready["state"] != core.Ready || ready["version"] != 5 || ready["generation"] != 0 {
		t.Fatalf("unblock after prerequisite acceptance = %+v, %v", ready, err)
	}
	if blocker, err := readTaskBlocker(s.db, task.ID); err != nil || blocker != nil {
		t.Fatalf("resolved blocker remains active: %+v, %v", blocker, err)
	}
	var history, events, assignments, directives int
	if err := s.db.QueryRow(`SELECT
		(SELECT count(*) FROM task_blockers WHERE task_id=?1 AND resolved_at IS NOT NULL AND resolution IS NOT NULL),
		(SELECT count(*) FROM events WHERE task_id=?1 AND kind IN ('TASK_BLOCKED','TASK_UNBLOCKED')),
		(SELECT count(*) FROM assignments WHERE task_id=?1),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE')`, task.ID).
		Scan(&history, &events, &assignments, &directives); err != nil || history != 2 || events != 4 || assignments != 0 || directives != 0 {
		t.Fatalf("unexpected history/events/assignments/directives: %d/%d/%d/%d, %v", history, events, assignments, directives, err)
	}
	if mode, err := s.RuntimeDispatchMode(); err != nil || mode != "PAUSED" {
		t.Fatalf("operator unblock changed the dispatch fence: %s, %v", mode, err)
	}
}

func TestTaskBlockerRejectsStaleForeignIncompleteAndAssignedTasks(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "blockers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, task, err := s.AdmitProjectTask("alpha", "bounded task", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct{ project, cause, detail, condition string }{
		{"beta", "MANUAL_HOLD", "details", "condition"},
		{"alpha", "", "details", "condition"},
		{"alpha", strings.Repeat("x", 65), "details", "condition"},
		{"alpha", "MANUAL_HOLD", " ", "condition"},
		{"alpha", "MANUAL_HOLD", "details", "line\nbreak"},
	} {
		if _, err := s.BlockTask(bad.project, task.ID, 1, bad.cause, bad.detail, bad.condition); err == nil {
			t.Fatalf("accepted invalid or out-of-scope blocker: %+v", bad)
		}
	}
	if _, err := s.BlockTask("alpha", task.ID, 2, "MANUAL_HOLD", "details", "condition"); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale blocker change = %v", err)
	}
	if _, err := s.BlockTask("alpha", task.ID, 1, "MANUAL_HOLD", "details", "condition"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UnblockTask("beta", task.ID, 2, "resolution"); err == nil {
		t.Fatal("foreign project resolved the hold")
	}
	if _, err := s.UnblockTask("alpha", task.ID, 2, " "); err == nil {
		t.Fatal("empty resolution removed the hold")
	}
	if _, err := s.UnblockTask("alpha", task.ID, 1, "resolution"); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale resolution = %v", err)
	}
	if result, err := s.UnblockTask("alpha", task.ID, 2, "resolution"); err != nil || result["state"] != core.Ready {
		t.Fatalf("ready task resolution = %+v, %v", result, err)
	}
	if err := s.EnrollSessionForProject("alpha-coordinator", "alpha"); err != nil {
		t.Fatal(err)
	}
	assignment, err := s.Claim(task.ID, "alpha-coordinator", 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.BlockTask("alpha", task.ID, 4, "MANUAL_HOLD", "details", "condition"); err == nil {
		t.Fatal("blocked a task that still has a live assignment")
	}
	var state, owner, assignmentState string
	var version, generation int
	if err := s.db.QueryRow(`SELECT t.state,t.version,t.generation,a.session_id,a.state FROM tasks t
		JOIN assignments a ON a.task_id=t.id AND a.id=? WHERE t.id=?`, assignment.ID, task.ID).
		Scan(&state, &version, &generation, &owner, &assignmentState); err != nil || state != core.Assigned || version != 4 ||
		generation != assignment.Generation || owner != assignment.SessionID || assignmentState != "CLAIMED" {
		t.Fatalf("rejected blocker altered ownership: %s/%d/%d/%s/%s, %v", state, version, generation, owner, assignmentState, err)
	}
}
