package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorDispatchRequiresExplicitGrantAndExactScope(t *testing.T) {
	s, planning, task := sessionAuthorityFixture(t)
	var encoded string
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key=?`, coordinatorGrantKey+planning.ProjectID).Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(encoded, "codex_executable") {
		t.Fatal("planning grant changed the legacy encoding")
	}
	if loaded, err := s.CoordinatorGrant(planning.ProjectID); err != nil || loaded != planning {
		t.Fatalf("legacy planning grant = %+v, %v", loaded, err)
	}
	if err := checkCoordinatorDispatchFixture(t, s, planning, ""); err == nil {
		t.Fatal("planning grant allowed a native dispatch decision")
	}
	if err := checkCoordinatorDispatchFixture(t, s, planning, task.ID); err == nil {
		t.Fatal("planning grant allowed a native dispatch claim")
	}
	executable := coordinatorExecutableFixture(t)
	grant, err := s.IssueCoordinatorDispatchGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, executable)
	if err != nil || grant.CodexExecutable != executable || grant.Version != planning.Version+1 || !grant.Active {
		t.Fatalf("native dispatch grant = %+v, %v", grant, err)
	}
	if err := checkCoordinatorDispatchFixture(t, s, planning, task.ID); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced planning grant = %v", err)
	}
	if err := checkCoordinatorDispatchFixture(t, s, grant, ""); err != nil {
		t.Fatalf("scoped native dispatch decision: %v", err)
	}
	if err := checkCoordinatorDispatchFixture(t, s, grant, task.ID); err != nil {
		t.Fatalf("scoped native dispatch claim: %v", err)
	}
	for _, project := range []string{grant.ProjectID, "other"} {
		_, foreign, err := s.AdmitProjectTask(project, "outside the granted mission", "CANARY")
		if err != nil {
			t.Fatal(err)
		}
		if err := checkCoordinatorDispatchFixture(t, s, grant, foreign.ID); err == nil {
			t.Fatal("native dispatch claim was allowed outside the granted mission")
		}
	}
	altered := grant
	altered.CodexExecutable = coordinatorExecutableFixture(t)
	if err := checkCoordinatorDispatchFixture(t, s, altered, task.ID); err == nil {
		t.Fatal("caller replaced the approved executable")
	}
	if err := os.Remove(executable); err != nil {
		t.Fatal(err)
	}
	if err := checkCoordinatorDispatchFixture(t, s, grant, task.ID); err == nil {
		t.Fatal("native dispatch remained available after removal of the approved file")
	}
	if err := s.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("unavailable executable disabled access to planning: %v", err)
	}
	revoked, err := s.RevokeCoordinatorGrant(grant.ProjectID, grant.Version)
	if err != nil || revoked.Active || revoked.Version != grant.Version+1 {
		t.Fatalf("revocation with unavailable executable = %+v, %v", revoked, err)
	}
	if err := checkCoordinatorDispatchFixture(t, s, grant, task.ID); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("revoked native dispatch grant = %v", err)
	}
	var claims, directives int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM assignments),
		(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE')`).Scan(&claims, &directives); err != nil || claims != 0 || directives != 0 {
		t.Fatalf("grant checks produced assignment or directive state: %d/%d, %v", claims, directives, err)
	}
}

func TestCoordinatorDispatchGrantRejectsUnvettedPathsAndRollsBackOnAuditFailure(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	executable := coordinatorExecutableFixture(t)
	for _, denied := range []string{"", "relative.exe", filepath.Dir(executable), executable + ".missing.exe"} {
		if _, err := s.IssueCoordinatorDispatchGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, denied); err == nil {
			t.Fatalf("unvetted path was accepted: %q", denied)
		}
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fixture_dispatch_audit_failure BEFORE INSERT ON events
		WHEN NEW.kind='COORDINATOR_GRANT_ISSUED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IssueCoordinatorDispatchGrant(planning.ProjectID, planning.MissionID, planning.SessionID, planning.Version, 2, executable); err == nil {
		t.Fatal("grant issue returned a success after its audit event failed")
	}
	if after, err := s.CoordinatorGrant(planning.ProjectID); err != nil || after != planning {
		t.Fatalf("failed grant issue changed the active policy: %+v, %v", after, err)
	}
}

func checkCoordinatorDispatchFixture(t *testing.T, s *Store, grant CoordinatorGrant, taskID string) error {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	return requireCoordinatorDispatch(tx, grant, taskID)
}

func coordinatorExecutableFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fixture-codex.exe")
	if err := os.WriteFile(path, []byte("inert file for path checks"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
