package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestRestoredHandoffRetainsCustodyThroughResume(t *testing.T) {
	source := openDispatchResumeFixture(t)
	_, task, err := source.AdmitProjectTask("lab", "Retain the fixture handoff", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := source.Claim(task.ID, "coordinator", task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Checkpoint(assignment, "fixture handoff"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	backup, destination := filepath.Join(root, "backup.db"), filepath.Join(root, "restored", "state.db")
	if err := source.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, destination); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if _, err := restored.db.Exec(`CREATE TRIGGER ignore_restore_clear BEFORE DELETE ON runtime_state
		WHEN OLD.key='restore_pending' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := restored.ResumeDispatchWithManifest("lab", "coordinator", 2, func() (func() error, error) {
		t.Fatal("resume projected activation with an uncleared restore marker")
		return nil, nil
	}); err == nil || !strings.Contains(err.Error(), "resumed dispatch state") {
		t.Fatalf("resume accepted an ignored restore marker deletion: %v", err)
	}
	assertDispatchResumeState(t, restored, "PAUSED", 2, 0)
	if _, err := restored.db.Exec(`DROP TRIGGER ignore_restore_clear`); err != nil {
		t.Fatal(err)
	}
	if err := restored.ResumeDispatchWithManifest("lab", "coordinator", 2, nil); err != nil {
		t.Fatalf("a handoff awaiting verification blocked restored dispatch: %v", err)
	}
	var state string
	if err := restored.db.QueryRow(`SELECT state FROM assignments WHERE id=? AND generation=?`, assignment.ID, assignment.Generation).Scan(&state); err != nil || state != "HANDOFF" {
		t.Fatalf("resume lost restored handoff custody: %q, %v", state, err)
	}
}

func TestDispatchResumeUsesExactGenerationAndPreservesOwnership(t *testing.T) {
	s := openDispatchResumeFixture(t)
	mission, task, err := s.AdmitProjectTask("lab", "bounded work", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(task.ID, "coordinator", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	pausedGeneration, err := s.DispatchGeneration()
	if err != nil || pausedGeneration != 2 {
		t.Fatalf("paused dispatch generation = %d, %v", pausedGeneration, err)
	}
	if _, err := s.db.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at)
		VALUES('unconsumed-audit','TASK_ADMITTED','{}','PENDING','fixture'),
		('reconciled-directive','TASK_DIRECTIVE','{}','RECONCILED_UNKNOWN','fixture')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO native_worker_provisions(id,project_id,mission_id,grant_version,
		coordinator_session_id,request_id,role,state,created_at,finished_at)
		VALUES('definite','lab',?,1,'coordinator','fixture-worker','implementation','FAILED_DEFINITE','fixture','fixture')`, mission.MissionID); err != nil {
		t.Fatal(err)
	}
	writes := 0
	manifestMode := "PAUSED"
	projectManifest := func() (func() error, error) {
		writes++
		manifestMode = "ACTIVE"
		return func() error { manifestMode = "PAUSED"; return nil }, nil
	}
	if err := s.SetDispatchModeWithManifest("ACTIVE", projectManifest); err == nil {
		t.Fatal("ordinary activation bypassed the paused runtime fence")
	}
	if err := s.ResumeDispatchWithManifest("lab", "coordinator", pausedGeneration-1, projectManifest); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale resume = %v", err)
	}
	if writes != 0 || manifestMode != "PAUSED" {
		t.Fatal("rejected operation projected an active manifest")
	}
	if err := s.ResumeDispatchWithManifest("lab", "coordinator", pausedGeneration, projectManifest); err != nil {
		t.Fatal(err)
	}
	if err := s.ResumeDispatchWithManifest("lab", "coordinator", pausedGeneration, projectManifest); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("replayed resume = %v", err)
	}
	if err := s.ResumeDispatchWithManifest("lab", "coordinator", pausedGeneration+1, projectManifest); err == nil {
		t.Fatal("resume accepted an already enabled runtime")
	}
	assertDispatchResumeState(t, s, "ENABLED", pausedGeneration+1, 1)
	var taskState, assignmentState, owner string
	var generation, outbox int
	if err := s.db.QueryRow(`SELECT t.state,a.state,a.session_id,t.generation,(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE')
		FROM tasks t JOIN assignments a ON a.task_id=t.id WHERE t.id=? AND a.id=?`, task.ID, a.ID).
		Scan(&taskState, &assignmentState, &owner, &generation, &outbox); err != nil || taskState != core.Assigned ||
		assignmentState != "CLAIMED" || owner != a.SessionID || generation != a.Generation || outbox != 1 || writes != 1 || manifestMode != "ACTIVE" {
		t.Fatalf("resume changed ownership or effects: %s/%s/%s/%d/%d, projections=%d mode=%s, %v",
			taskState, assignmentState, owner, generation, outbox, writes, manifestMode, err)
	}
}

func TestDispatchResumeRejectsUnresolvedExternalEffects(t *testing.T) {
	for _, fixture := range []struct{ kind, state string }{
		{"directive", "PENDING"}, {"directive", "SUBMITTED_UNKNOWN"}, {"directive", "DELIVERED_UNKNOWN"}, {"directive", "UNKNOWN"},
		{"provision", "PENDING"}, {"provision", "UNKNOWN"},
	} {
		t.Run(fixture.kind+"/"+fixture.state, func(t *testing.T) {
			s := openDispatchResumeFixture(t)
			if err := s.PauseDispatch(); err != nil {
				t.Fatal(err)
			}
			if fixture.kind == "directive" {
				if _, err := s.db.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at)
					VALUES('uncertain','TASK_DIRECTIVE','{}',?,'fixture')`, fixture.state); err != nil {
					t.Fatal(err)
				}
			} else {
				mission, _, err := s.AdmitProjectTask("other", "bounded fixture", "CANARY")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`INSERT INTO native_worker_provisions(id,project_id,mission_id,grant_version,
					coordinator_session_id,request_id,role,state,created_at)
					VALUES('uncertain','other',?,1,'coordinator','fixture-worker','implementation',?,'fixture')`, mission.MissionID, fixture.state); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			err := s.ResumeDispatchWithManifest("lab", "coordinator", 2, func() (func() error, error) { called = true; return nil, nil })
			if err == nil || !strings.Contains(err.Error(), "unresolved") || called {
				t.Fatalf("unresolved effect allowed manifest projection or misleading error: %t/%v", called, err)
			}
			assertDispatchResumeState(t, s, "PAUSED", 2, 0)
		})
	}
}

func TestDispatchResumeRestoresManifestOnWriteAndCommitFailure(t *testing.T) {
	for _, failure := range []string{"manifest write", "commit"} {
		t.Run(failure, func(t *testing.T) {
			s := openDispatchResumeFixture(t)
			if err := s.PauseDispatch(); err != nil {
				t.Fatal(err)
			}
			writeErr := errors.New("fixture manifest write failed")
			if failure == "commit" {
				if _, err := s.db.Exec(`CREATE TABLE fixture_dispatch_commit_link (
					mission_id TEXT NOT NULL REFERENCES missions(id) DEFERRABLE INITIALLY DEFERRED);
					CREATE TRIGGER fixture_dispatch_commit_failure AFTER INSERT ON events
					WHEN NEW.kind='DISPATCH_RESUMED' BEGIN INSERT INTO fixture_dispatch_commit_link VALUES('missing'); END;`); err != nil {
					t.Fatal(err)
				}
				writeErr = nil
			}
			manifest := "PAUSED"
			var writes, restores int
			err := s.ResumeDispatchWithManifest("lab", "coordinator", 2, func() (func() error, error) {
				writes++
				manifest = "ACTIVE"
				return func() error {
					restores++
					manifest = "PAUSED"
					return nil
				}, writeErr
			})
			if err == nil || writes != 1 || restores != 1 || manifest != "PAUSED" {
				t.Fatalf("compensation after %s = %s/%d/%d, %v", failure, manifest, writes, restores, err)
			}
			if writeErr != nil && !errors.Is(err, writeErr) {
				t.Fatalf("manifest failure lost the original error: %v", err)
			}
			assertDispatchResumeState(t, s, "PAUSED", 2, 0)
			if failure == "commit" {
				if _, err := s.db.Exec(`DROP TRIGGER fixture_dispatch_commit_failure`); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.ResumeDispatchWithManifest("lab", "coordinator", 2, nil); err != nil {
				t.Fatalf("failed operation left the store unusable: %v", err)
			}
			assertDispatchResumeState(t, s, "ENABLED", 3, 1)
		})
	}
}

func openDispatchResumeFixture(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "dispatch-resume.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	return s
}

func assertDispatchResumeState(t *testing.T, s *Store, wantMode string, wantGeneration, wantEvents int) {
	t.Helper()
	if mode, err := s.RuntimeDispatchMode(); err != nil || mode != wantMode {
		t.Fatalf("runtime dispatch mode = %s, %v; want %s", mode, err, wantMode)
	}
	if generation, err := s.DispatchGeneration(); err != nil || generation != wantGeneration {
		t.Fatalf("runtime generation = %d, %v; want %d", generation, err, wantGeneration)
	}
	var events int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='DISPATCH_RESUMED'`).Scan(&events); err != nil || events != wantEvents {
		t.Fatalf("dispatch audit count = %d, %v; want %d", events, err, wantEvents)
	}
}
