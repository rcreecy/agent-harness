package store

import (
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestMissionCompletionBlockersUseExactMissionAndProject(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "completion.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mission, task, outboxID := completionDirectiveFixture(t, s, "alpha", "alpha-worker-1")
	_, peerTask, _ := completionDirectiveFixture(t, s, "alpha", "alpha-worker-2")
	_, foreignTask, _ := completionDirectiveFixture(t, s, "beta", "beta-worker")
	for _, state := range []string{"SUBMITTED_UNKNOWN", "UNKNOWN", "DELIVERED_UNKNOWN", "DELIVERED"} {
		if _, err := s.db.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at)
			SELECT ?,kind,payload,?,created_at FROM outbox WHERE id=?`, "fixture-"+state, state, outboxID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at)
		SELECT 'fixture-disposition',kind,payload,'UNKNOWN',created_at FROM outbox WHERE id=?`, outboxID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReconcileUnknownOutbox("alpha", "fixture-disposition", "fixture-request", "operator recorded unresolved delivery"); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ project, task, impact string }{
		{"alpha", task.ID, "P0"}, {"alpha", "", "P1"}, {"alpha", task.ID, "P2"}, {"alpha", peerTask.ID, "P0"},
		{"beta", "", "P1"}, {"beta", foreignTask.ID, "P1"},
	} {
		if _, err := s.RecordFinding(entry.project, entry.task, "fixture-revision", "fixture invariant", entry.impact, "high"); err != nil {
			t.Fatal(err)
		}
	}
	disposed, err := s.RecordFinding("alpha", task.ID, "fixture-revision", "disposed fixture invariant", "P0", "high")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DispositionFinding(disposed["finding_id"].(string), "alpha", 1, "fixture-revision", "VERIFIED",
		"revision=fixture-revision;applies_to=fixture-revision;ref=fixture-proof;assurance=OBSERVED"); err != nil {
		t.Fatal(err)
	}

	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	got, err := missionCompletionBlockers(tx, "alpha", mission.MissionID)
	want := map[string]int{"unresolved_directives": 4, "blocking_findings": 2, "unresolved_worker_provisions": 0}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("completion blockers = %+v, %v; want %+v", got, err, want)
	}
}

func TestMissionCompletionFailsClosedForMalformedOrUnattributedDirectives(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "completion.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mission, task, outboxID := completionDirectiveFixture(t, s, "alpha", "alpha-worker")
	_, _, foreignOutboxID := completionDirectiveFixture(t, s, "beta", "beta-worker")
	var payload string
	if err := s.db.QueryRow(`SELECT payload FROM outbox WHERE id=?`, outboxID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ name, outbox, payload string }{
		{"invalid JSON", outboxID, `{"task_id":`},
		{"forged project assertion", outboxID, strings.Replace(payload, `"project_id":"alpha"`, `"project_id":"beta"`, 1)},
		{"missing assignment", outboxID, `{"project_id":"alpha","task_id":` + Marshal(task.ID) + `}`},
		{"primitive generation type", outboxID, strings.Replace(payload, `"generation":1`, `"generation":true`, 1)},
		{"duplicate authority field", outboxID, strings.TrimSuffix(payload, "}") + `,"task_id":` + Marshal(task.ID) + `}`},
		{"oversized scope data", outboxID, strings.TrimSuffix(payload, "}") + `,"extra":"` + strings.Repeat("x", maxCompletionDirectiveBytes) + `"}`},
		{"unattributable foreign row", foreignOutboxID, `{"assignment_id":"wrong"}`},
	} {
		t.Run(entry.name, func(t *testing.T) {
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec(`UPDATE outbox SET payload=? WHERE id=?`, entry.payload, entry.outbox); err != nil {
				t.Fatal(err)
			}
			got, err := missionCompletionBlockers(tx, "alpha", mission.MissionID)
			if got != nil || !errors.Is(err, errUnattributedMissionDirective) || strings.Contains(err.Error(), "beta") {
				t.Fatalf("unsafe directive completion status = %+v, %v", got, err)
			}
		})
	}
	if _, err := s.db.Exec(`UPDATE outbox SET state='DELIVERED' WHERE id=?`, outboxID); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	got, err := missionCompletionBlockers(tx, "alpha", mission.MissionID)
	if err != nil || !reflect.DeepEqual(got, map[string]int{"unresolved_directives": 0, "blocking_findings": 0, "unresolved_worker_provisions": 0}) {
		t.Fatalf("valid unrelated directive blocked completion: %+v, %v", got, err)
	}
}

func completionDirectiveFixture(t *testing.T, s *Store, projectID, sessionID string) (core.Mission, core.Task, string) {
	t.Helper()
	if err := s.EnrollSessionForProjectRole(sessionID, projectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	m, task, err := s.AdmitProjectTaskForRole(projectID, "bounded fixture", "CANARY", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	_, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, sessionID, projectID, task.Version, "claim-"+sessionID)
	if err != nil {
		t.Fatal(err)
	}
	return m, task, outboxID
}
