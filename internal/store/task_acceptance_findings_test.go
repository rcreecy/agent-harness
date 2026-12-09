package store

import (
	"errors"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
)

func TestTaskAcceptanceBlocksOnRelevantMaterialFindings(t *testing.T) {
	db, err := Open(filepath.Join(t.TempDir(), "acceptance.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const project, session = "lab", "coordinator"
	mission, task, err := db.AdmitProjectTask(project, "blocked branch", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, peer, err := db.AdmitTaskForMission(project, mission.MissionID, "independent branch", "TEST", core.RoleCoordinator, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := db.AdmitTaskForMission(project, mission.MissionID, "dependency", "TEST", core.RoleCoordinator, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject(session, project); err != nil {
		t.Fatal(err)
	}
	prepare := func(task core.Task) (core.Assignment, string) {
		t.Helper()
		assignment, err := db.Claim(task.ID, session, task.Version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Checkpoint(assignment, "{}"); err != nil {
			t.Fatal(err)
		}
		evidenceID, err := db.SubmitEvidence(assignment, "TEST", "OBSERVED", "sha256:fixture")
		if err != nil {
			t.Fatal(err)
		}
		return assignment, evidenceID
	}
	blocker, err := db.RecordFinding(project, task.ID, "rev", "blocking invariant", "P1", "high")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.RecordFinding(project, task.ID, "rev", "minor invariant", "P2", "high"); err != nil {
		t.Fatal(err)
	}
	peerAssignment, peerEvidence := prepare(peer)
	if err := db.Accept(peerAssignment, peerEvidence); err != nil {
		t.Fatalf("unrelated task was held: %v", err)
	}
	assignment, evidenceID := prepare(task)
	if err := db.Accept(assignment, evidenceID); !errors.Is(err, errBlockingTaskFindings) {
		t.Fatalf("task finding did not block acceptance: %v", err)
	}
	if status, err := db.StatusForProject(dependent.ID, project); err != nil || status["state"] != core.Pending {
		t.Fatalf("blocked task released its dependent: %v, %v", status, err)
	}
	const disposition = "revision=rev;applies_to=rev;ref=fixture-check;assurance=OBSERVED"
	if _, err := db.DispositionFinding(blocker["finding_id"].(string), project, 1, "rev", "VERIFIED", disposition); err != nil {
		t.Fatal(err)
	}
	projectBlocker, err := db.RecordFinding(project, "", "rev", "project invariant", "P0", "high")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(assignment, evidenceID); !errors.Is(err, errBlockingTaskFindings) {
		t.Fatalf("project finding did not block acceptance: %v", err)
	}
	if _, err := db.DispositionFinding(projectBlocker["finding_id"].(string), project, 1, "rev", "VERIFIED", disposition); err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(assignment, evidenceID); err != nil {
		t.Fatalf("nonblocking finding prevented acceptance: %v", err)
	}
	if status, err := db.StatusForProject(dependent.ID, project); err != nil || status["state"] != core.Ready {
		t.Fatalf("dependent stayed held after acceptance: %v, %v", status, err)
	}
}
