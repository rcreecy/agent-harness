package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorObjectiveHistoryBoundsAndIntegrity(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant, err := s.IssueCoordinatorObjectiveGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, "", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 10; i++ {
		if _, err := s.CoordinatorAmendObjective(grant, fmt.Sprintf("amend-%d", i), i, fmt.Sprintf("objective %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	view, err := s.CoordinatorObjectiveHistory(grant)
	if err != nil || !view.Truncated || len(view.Amendments) != 8 || view.Amendments[0].RequestID != "amend-10" || view.Amendments[7].Version != 4 || view.Rationale != "UNAVAILABLE" {
		t.Fatalf("objective history bounds: %+v %v", view, err)
	}
	scope := "coordinator_mission_amend/" + Marshal([2]string{grant.ProjectID, grant.MissionID})
	if _, err := s.db.Exec(`UPDATE idempotency SET payload_hash=? WHERE scope=? AND request_id='amend-10'`, strings.Repeat("0", 64), scope); err != nil {
		t.Fatal(err)
	}
	if view, err := s.CoordinatorObjectiveHistory(grant); err == nil || view.MissionID != "" {
		t.Fatal("corrupt objective history treated as valid")
	}
	// Even an identical earlier objective cannot masquerade as current when
	// the most recent atomic receipt or audit record is lost.
	if _, err := s.db.Exec(`DELETE FROM idempotency WHERE scope=? AND request_id='amend-10'`, scope); err != nil {
		t.Fatal(err)
	}
	if view, err := s.CoordinatorObjectiveHistory(grant); err == nil || view.MissionID != "" {
		t.Fatal("missing amendment receipt treated as valid")
	}
	if _, err := s.db.Exec(`DELETE FROM events WHERE kind='MISSION_OBJECTIVE_AMENDED' AND json_extract(payload,'$.result.request_id')='amend-9'`); err != nil {
		t.Fatal(err)
	}
	if view, err := s.CoordinatorObjectiveHistory(grant); err == nil || view.MissionID != "" {
		t.Fatal("mismatched amendment event and receipt treated as valid")
	}
}

func TestCoordinatorObjectiveAmendmentIsVersionedAndPreservesWork(t *testing.T) {
	s, planning, task := sessionAuthorityFixture(t)
	if _, err := s.CoordinatorAmendObjective(planning, "objective", 1, "changed objective"); err == nil {
		t.Fatal("ordinary planning grant changed the objective")
	}
	var legacy string
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key=?`, coordinatorGrantKey+planning.ProjectID).Scan(&legacy); err != nil ||
		strings.Contains(legacy, "allow_objective_amendment") {
		t.Fatalf("planning grant changed its canonical encoding: %s, %v", legacy, err)
	}
	assignment, err := s.Claim(task.ID, planning.SessionID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.StatusForProject(task.ID, planning.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.IssueCoordinatorObjectiveGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, "", "")
	if err != nil || !grant.AllowObjectiveAmendment || !grant.Active || grant.Version != planning.Version+1 {
		t.Fatalf("explicit amendment grant = %+v, %v", grant, err)
	}
	if _, err := s.CoordinatorAmendObjective(grant, "stale", 2, "outdated edit"); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale mission version = %v", err)
	}
	for _, invalid := range []string{"   ", "invalid\000objective", strings.Repeat("x", maxMissionObjectiveCharacters+1)} {
		if _, err := s.CoordinatorAmendObjective(grant, "invalid", 1, invalid); err == nil {
			t.Fatal("invalid objective was accepted")
		}
	}
	objective := "Near-term implementation objective.\nPreserve ongoing work."
	changed, err := s.CoordinatorAmendObjective(grant, "objective", 1, objective)
	want := map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID, "objective": objective, "state": core.MissionActive, "version": 2}
	if err != nil || !reflect.DeepEqual(changed, want) {
		t.Fatalf("objective amendment = %+v, %v; want %+v", changed, err, want)
	}
	if after, err := s.StatusForProject(task.ID, grant.ProjectID); err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("objective amendment changed task state: before=%+v after=%+v, %v", before, after, err)
	}
	if view, err := s.ProjectSnapshot(grant.ProjectID); err != nil || len(view.Assignments.Items) != 1 ||
		view.Assignments.Items[0].ID != assignment.ID || view.Assignments.Items[0].Generation != assignment.Generation ||
		view.Assignments.Items[0].SessionID != assignment.SessionID || view.Assignments.Items[0].State != assignment.State {
		t.Fatalf("objective amendment changed assignment ownership: %+v, %v", view.Assignments, err)
	}
	if err := s.EnrollSessionForProject("replacement", grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	replacement, err := s.IssueCoordinatorObjectiveGrant(grant.ProjectID, grant.MissionID, "replacement", grant.Version, 2, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAmendObjective(grant, "objective", 1, objective); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale coordinator could replay the amendment: %v", err)
	}
	if replay, err := s.CoordinatorAmendObjective(replacement, "objective", 1, objective); err != nil || !reflect.DeepEqual(replay, changed) {
		t.Fatalf("authorized replacement replay = %+v, %v", replay, err)
	}
	if _, err := s.CoordinatorAmendObjective(replacement, "objective", 2, objective); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("request identity ignored the expected mission version: %v", err)
	}
	if _, err := s.CoordinatorAmendObjective(replacement, "objective", 1, "different objective"); err == nil || !strings.Contains(err.Error(), "different payload") {
		t.Fatalf("request identity ignored the changed objective: %v", err)
	}
	if _, err := s.Checkpoint(assignment, "fixture handoff"); err != nil {
		t.Fatal(err)
	}
	evidence, err := s.SubmitEvidence(assignment, "CANARY", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(assignment, evidence); err != nil {
		t.Fatal(err)
	}
	terminal, err := s.ContinueMission(grant.ProjectID, grant.MissionID, "complete")
	if err != nil || terminal["mission_state"] != core.MissionCompleted || terminal["mission_version"] != 3 {
		t.Fatalf("terminal fixture state = %+v, %v", terminal, err)
	}
	if _, err := s.IssueCoordinatorObjectiveGrant(grant.ProjectID, grant.MissionID, "replacement", replacement.Version, 2, "", ""); err == nil {
		t.Fatal("issued amendment authority for a terminal mission")
	}
	if _, err := s.CoordinatorAmendObjective(replacement, "new-objective", 3, "late objective"); err == nil {
		t.Fatal("fresh objective amendment was accepted after completion")
	}
	if replay, err := s.CoordinatorAmendObjective(replacement, "objective", 1, objective); err != nil || !reflect.DeepEqual(replay, changed) {
		t.Fatalf("terminal exact replay = %+v, %v", replay, err)
	}
	var audits int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='MISSION_OBJECTIVE_AMENDED'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("version checks or replay changed the audit count: %d, %v", audits, err)
	}
}

func TestCoordinatorObjectiveAmendmentValidatesGrantAndRollsBackAuditFailure(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	if _, err := s.IssueCoordinatorObjectiveGrant(planning.ProjectID, planning.MissionID, planning.SessionID,
		planning.Version, 2, "relative-codex.exe", ""); err == nil {
		t.Fatal("amendment grant bypassed executable validation")
	}
	if _, err := s.IssueCoordinatorObjectiveGrant(planning.ProjectID, planning.MissionID, planning.SessionID,
		planning.Version, 2, "", filepath.Join(t.TempDir(), "missing.sock")); err == nil {
		t.Fatal("amendment grant bypassed socket validation")
	}
	if err := s.EnrollSessionForProject("foreign", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorObjectiveGrant(planning.ProjectID, planning.MissionID, "foreign", planning.Version, 2, "", ""); err == nil {
		t.Fatal("foreign coordinator received objective amendment authority")
	}
	grant, err := s.IssueCoordinatorObjectiveGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_objective_audit_failure BEFORE INSERT ON events
		WHEN NEW.kind='MISSION_OBJECTIVE_AMENDED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAmendObjective(grant, "retry", 1, "new objective"); err == nil {
		t.Fatal("amendment survived failure to write its audit event")
	}
	var version int
	var objective string
	if err := s.db.QueryRow(`SELECT version,objective FROM missions WHERE id=?`, grant.MissionID).Scan(&version, &objective); err != nil ||
		version != 1 || objective != "bounded authority fixture" {
		t.Fatalf("failed amendment changed the objective or version: %q/%d, %v", objective, version, err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fixture_objective_audit_failure`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorAmendObjective(grant, "retry", 1, "new objective"); err != nil {
		t.Fatalf("aborted amendment consumed the request identity: %v", err)
	}
}
