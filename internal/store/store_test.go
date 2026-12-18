package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/observe"
)

func TestSyntheticMissionRestartAndStaleGeneration(t *testing.T) {
	db := filepath.Join(t.TempDir(), "lab.db")
	s, err := Open(db)
	if err != nil {
		t.Fatal(err)
	}
	m := core.Mission{ProjectID: core.NewID(), MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "one task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("session", m.ProjectID); err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(task.ID, "session", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Checkpoint(a, `{"x":1}`); err != nil {
		t.Fatal(err)
	}
	e, err := s.SubmitEvidence(a, "G", "OBSERVED", "sha256:test")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Accept(a, e); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(task.ID, "session", 1); err == nil {
		t.Fatal("accepted task must not be claimed")
	}
	if _, err = s.Checkpoint(core.Assignment{ID: a.ID, TaskID: a.TaskID, Generation: a.Generation + 1}, `{}`); err != core.ErrStaleGeneration {
		t.Fatalf("got %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v, err := s.Status(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if v["state"] != "ACCEPTED" {
		t.Fatalf("restart lost state: %#v", v)
	}
}

func TestContinueMissionIsDurableIdempotentAndCompletes(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "project", MissionID: core.NewID(), Objective: "bounded mission", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "bounded task", RequiredGate: "G", RequiredRole: core.RoleCoordinator, Version: 1}
	if err := s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	first, err := s.ContinueMission(m.ProjectID, m.MissionID, "continue-1")
	if err != nil {
		t.Fatal(err)
	}
	if first["action"] != "DISPATCH" || first["task_id"] != task.ID {
		t.Fatalf("unexpected dispatch decision: %#v", first)
	}
	replay, err := s.ContinueMission(m.ProjectID, m.MissionID, "continue-1")
	if err != nil {
		t.Fatal(err)
	}
	if storeJSON(first) != storeJSON(replay) {
		t.Fatalf("continuation replay changed result: first=%#v replay=%#v", first, replay)
	}
	if err := s.EnrollSessionForProject("coord", m.ProjectID); err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(task.ID, "coord", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(a, "checkpoint"); err != nil {
		t.Fatal(err)
	}
	evidence, err := s.SubmitEvidence(a, "G", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	completed, err := s.ContinueMission(m.ProjectID, m.MissionID, "continue-2")
	if err != nil {
		t.Fatal(err)
	}
	if completed["action"] != "COMPLETE" || completed["mission_state"] != core.MissionCompleted {
		t.Fatalf("unexpected completion decision: %#v", completed)
	}
}

func TestContinueMissionNeverCompletesUnknownTaskState(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "project", MissionID: core.NewID(), Objective: "bounded mission", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "pending task", RequiredGate: "G", Version: 1}
	if err := s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE tasks SET state='PENDING' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	result, err := s.ContinueMission(m.ProjectID, m.MissionID, "unknown-state-1")
	if err != nil {
		t.Fatal(err)
	}
	if result["action"] != "WAIT" || result["mission_state"] != core.MissionActive {
		t.Fatalf("unknown task state was not fenced: %#v", result)
	}
}

func TestReconcileUnknownOutboxPreservesUncertainty(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "project", MissionID: core.NewID(), Objective: "mission", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "task", RequiredGate: "G", Version: 1}
	if err := s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("session", m.ProjectID); err != nil {
		t.Fatal(err)
	}
	a, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, "session", m.ProjectID, 1, "unknown-reconcile")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxState(outboxID, "UNKNOWN"); err != nil {
		t.Fatal(err)
	}
	result, err := s.ReconcileUnknownOutbox(m.ProjectID, outboxID, "reconcile-unknown-1", "operator confirmed writer stopped; effect remains unproven")
	if err != nil || result["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("unexpected reconciliation: %#v %v", result, err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM outbox WHERE id=?`, outboxID).Scan(&state); err != nil || state != "RECONCILED_UNKNOWN" {
		t.Fatalf("unexpected outbox state: %q %v", state, err)
	}
	if a.State == "" {
		t.Fatal("assignment fixture was not created")
	}
	replay, err := s.ReconcileUnknownOutbox(m.ProjectID, outboxID, "reconcile-unknown-1", "operator confirmed writer stopped; effect remains unproven")
	if err != nil || replay["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("reconciliation replay failed: %#v %v", replay, err)
	}
	report, err := s.ReconcileReport(m.ProjectID, "")
	if err != nil || report["unknown_outbox"].(int) != 0 {
		t.Fatalf("reconciled unknown remained blocking: %#v %v", report, err)
	}
}

func TestReconcileSubmittedOutboxRequiresPausedDispatch(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mission, _, outboxID := completionDirectiveFixture(t, s, "alpha", "worker")
	if err := s.SetOutboxSubmittedUnknown(outboxID, "fixture-queue"); err != nil {
		t.Fatal(err)
	}
	report, err := s.ReconcileReport(mission.ProjectID, "")
	if err != nil {
		t.Fatal(err)
	}
	items := report["unresolved_native_directive_items"].([]map[string]string)
	if len(items) != 1 || items[0]["outbox_id"] != outboxID || items[0]["state"] != "SUBMITTED_UNKNOWN" {
		t.Fatalf("could not discover unresolved directive: %v", items)
	}
	reason := "native writer independently checked and delivery remains unconfirmed"
	if _, err := s.ReconcileUnknownOutbox(mission.ProjectID, outboxID, "fixture-disposition", reason); err == nil {
		t.Fatal("submitted directive was reconciled while dispatch was enabled")
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	result, err := s.ReconcileUnknownOutbox(mission.ProjectID, outboxID, "fixture-disposition", reason)
	if err != nil || result["previous_state"] != "SUBMITTED_UNKNOWN" || result["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("unexpected disposition: %#v %v", result, err)
	}
}

func storeJSON(value map[string]any) string { return Marshal(value) }

func TestStatusIncludesProjectHookObservationSummary(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "lab", MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "one task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("native", "lab"); err != nil {
		t.Fatal(err)
	}
	event, err := observe.Normalize("instance", "lab", "native", "UserPromptSubmit", "fixture", []byte(`{"session_id":"native"}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.RecordObservation(event); err != nil {
		t.Fatal(err)
	}
	status, err := s.Status(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if status["hook_observation"] == nil {
		t.Fatalf("missing hook observation summary: %#v", status)
	}
}

func TestFindingDispositionRequiresVersionAndEvidence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f, err := s.RecordFinding("lab", "", "rev-1", "required gate is proven", "P1", "high")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DispositionFinding(f["finding_id"].(string), "lab", 1, "rev-1", "VERIFIED", "revision=rev-1;applies_to=rev-1;ref=test-evidence;assurance=OBSERVED"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.DispositionFinding(f["finding_id"].(string), "lab", 1, "rev-1", "VERIFIED", "revision=rev-1;applies_to=rev-1;ref=replay;assurance=OBSERVED"); err == nil {
		t.Fatal("stale disposition unexpectedly succeeded")
	}
}

func TestClaimRejectsSessionFromOtherProject(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "project-a", MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "one task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("session-b", "project-b"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(task.ID, "session-b", 1); err == nil {
		t.Fatal("cross-project claim unexpectedly succeeded")
	}
}

func TestFindingRejectsCrossProjectTask(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "project-a", MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "one task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RecordFinding("project-b", task.ID, "rev", "invariant", "P1", "high"); err == nil {
		t.Fatal("cross-project finding unexpectedly succeeded")
	}
}

func TestKnowledgeRemainsProposedAndProjectScoped(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	proposal, err := s.ProposeKnowledge("lab", "decision", "M4", "evidence-1", "high", "hook coverage is metadata-only")
	if err != nil {
		t.Fatal(err)
	}
	if proposal["status"] != "PROPOSED" {
		t.Fatalf("proposal was promoted: %#v", proposal)
	}
	rows, err := s.QueryKnowledge("lab", "metadata-only", 50)
	if err != nil || len(rows) != 1 || rows[0]["status"] != "PROPOSED" {
		t.Fatalf("query mismatch: %#v %v", rows, err)
	}
	other, err := s.QueryKnowledge("other", "metadata-only", 50)
	if err != nil || len(other) != 0 {
		t.Fatalf("cross-project knowledge leaked: %#v %v", other, err)
	}
}

func TestAdmitRejectsMissionIdentityConflict(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	missionID := core.NewID()
	first := core.Mission{ProjectID: "project-a", MissionID: missionID, Objective: "one", Authority: "operator", PolicyVersion: 1}
	if err = s.Admit(first, core.Task{ID: core.NewID(), MissionID: missionID, Objective: "task-a", RequiredGate: "G", Version: 1}); err != nil {
		t.Fatal(err)
	}
	conflict := core.Mission{ProjectID: "project-b", MissionID: missionID, Objective: "one", Authority: "operator", PolicyVersion: 1}
	if err = s.Admit(conflict, core.Task{ID: core.NewID(), MissionID: missionID, Objective: "task-b", RequiredGate: "G", Version: 1}); err == nil {
		t.Fatal("mission identity conflict unexpectedly accepted")
	}
}

func TestIdempotentReplayRevalidatesProjectEnrollment(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: "project-a", MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("session", "project-a"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimIdempotent(task.ID, "session", 1, "request"); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("session", "project-b"); err == nil {
		t.Fatal("enrollment rebound a session to another project")
	}
	if err = s.RetireSession("project-a", "session"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ClaimIdempotent(task.ID, "session", 1, "request"); err == nil {
		t.Fatal("replay bypassed retired project enrollment")
	}
}

func TestBackupAndRestoreVerifyIntegrityAndRefuseOverwrite(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.db")
	backup := filepath.Join(root, "backup.db")
	restored := filepath.Join(root, "restored.db")
	artifactRoot := filepath.Join(root, "artifacts")
	restoredArtifacts := filepath.Join(root, "restored-artifacts")
	if err := os.MkdirAll(artifactRoot, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactRoot, "evidence.txt"), []byte("evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DemoForProject("lab"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RegisterArtifact("lab", "", artifactRoot, "evidence.txt"); err != nil {
		t.Fatal(err)
	}
	if err = s.BackupWithArtifacts(backup, artifactRoot); err != nil {
		t.Fatal(err)
	}
	if err = s.Backup(backup); err == nil {
		t.Fatal("backup overwrite unexpectedly allowed")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if err = RestoreWithArtifacts(backup, restored, restoredArtifacts); err != nil {
		t.Fatal(err)
	}
	if err = Restore(backup, restored); err == nil {
		t.Fatal("restore overwrite unexpectedly allowed")
	}
	r, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err = r.QueryKnowledge("lab", "", 50); err != nil {
		t.Fatal(err)
	}
	recovery, err := r.RecoveryStatus(restoredArtifacts)
	if err != nil || recovery["dispatch_mode"] != "PAUSED" || recovery["unknown_outbox"].(int) == 0 || len(recovery["orphan_artifacts"].([]string)) != 0 {
		t.Fatalf("restore recovery state incorrect: %#v %v", recovery, err)
	}
	if _, err = os.Stat(filepath.Join(restoredArtifacts, "evidence.txt")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(restoredArtifacts, "orphan.txt"), []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	recovery, err = r.RecoveryStatus(restoredArtifacts)
	if err != nil || len(recovery["orphan_artifacts"].([]string)) != 1 || recovery["orphan_artifacts"].([]string)[0] != "orphan.txt" {
		t.Fatalf("orphan artifact was not reported: %#v %v", recovery, err)
	}
}

func TestRestoreDoesNotPublishBeforePauseSucceeds(t *testing.T) {
	root := t.TempDir()
	backup, destination := filepath.Join(root, "backup.db"), filepath.Join(root, "restore", "state.db")
	source, err := Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if _, err = source.DemoForProject("lab"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.db.Exec(`CREATE TRIGGER fixture_restore_fault BEFORE UPDATE OF state ON outbox
		WHEN NEW.state='UNKNOWN' BEGIN SELECT RAISE(ABORT,'fixture rejects pause'); END`); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, destination); err == nil || !strings.Contains(err.Error(), "fixture rejects pause") {
		t.Fatalf("restore did not encounter the injected pause failure: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("restore exposed a destination before pausing: %v", err)
	}
	if _, err := source.db.Exec(`DROP TRIGGER fixture_restore_fault`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.db.Exec(`CREATE TRIGGER fixture_ignore_pause BEFORE UPDATE ON runtime_state
		WHEN NEW.key='dispatch_mode' AND NEW.value='PAUSED' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, destination); err == nil || !strings.Contains(err.Error(), "did not retain the pause fence") {
		t.Fatalf("restore accepted an ignored pause update: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("restore exposed a destination without its pause fence: %v", err)
	}
	if _, err := source.db.Exec(`DROP TRIGGER fixture_ignore_pause`); err != nil {
		t.Fatal(err)
	}
	if _, err := source.db.Exec(`CREATE TRIGGER fixture_ignore_restore_custody BEFORE INSERT ON runtime_state
		WHEN NEW.key='restore_pending' BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, destination); err == nil || !strings.Contains(err.Error(), "did not retain the pause fence") {
		t.Fatalf("restore accepted an absent custody marker: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("restore exposed a destination without its custody marker: %v", err)
	}
	if _, err := source.db.Exec(`DROP TRIGGER fixture_ignore_restore_custody`); err != nil {
		t.Fatal(err)
	}
	journal := destination + "-journal"
	if err := os.WriteFile(journal, []byte("stale destination journal"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, destination); err == nil || !strings.Contains(err.Error(), "existing SQLite sidecar") {
		t.Fatalf("restore accepted a stale journal: %v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("restore published over stale SQLite state: %v", err)
	}
	if err := os.Remove(journal); err != nil {
		t.Fatal(err)
	}
	if err := Restore(backup, destination); err != nil {
		t.Fatalf("restore could not reuse the destination after the failed attempt: %v", err)
	}
	occupied := filepath.Join(root, "occupied.db")
	if err := os.WriteFile(occupied, []byte("existing destination"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishRestoredDatabase(destination, occupied); err == nil {
		t.Fatal("publish replaced an occupied destination")
	}
	if body, err := os.ReadFile(occupied); err != nil || string(body) != "existing destination" {
		t.Fatalf("publish changed the occupied destination: %q, %v", body, err)
	}
}

func TestRestoreRejectsCorruptedBackup(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.db")
	backup := filepath.Join(root, "backup.db")
	corrupt := filepath.Join(root, "corrupt.db")
	s, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	data[0] ^= 0xff
	if err = os.WriteFile(corrupt, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = Restore(corrupt, filepath.Join(root, "rejected.db")); err == nil {
		t.Fatal("corrupted backup was restored")
	}
}

func TestBackupRejectsUnwritableDestinationShape(t *testing.T) {
	root := t.TempDir()
	s, err := Open(filepath.Join(root, "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	parentFile := filepath.Join(root, "parent-file")
	if err = os.WriteFile(parentFile, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.Backup(filepath.Join(parentFile, "backup.db")); err == nil {
		t.Fatal("unwritable destination shape unexpectedly accepted")
	}
}

func TestRestoreRejectsForeignSQLiteDatabase(t *testing.T) {
	root := t.TempDir()
	foreign := filepath.Join(root, "foreign.db")
	db, err := sql.Open("sqlite", "file:"+foreign)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TABLE unrelated(value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = Restore(foreign, filepath.Join(root, "restored.db")); err == nil {
		t.Fatal("foreign SQLite database was accepted")
	}
}

func TestDuplicateClaimDoesNotCreateSecondAssignment(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: core.NewID(), MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "one task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("one", m.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(task.ID, "one", 1); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Claim(task.ID, "two", 1); err == nil {
		t.Fatal("duplicate claim unexpectedly succeeded")
	}
}

func TestIdempotentClaimReplaysSameAssignment(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := core.Mission{ProjectID: core.NewID(), MissionID: core.NewID(), Objective: "test", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "one task", RequiredGate: "G", Version: 1}
	if err = s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err = s.EnrollSessionForProject("session", m.ProjectID); err != nil {
		t.Fatal(err)
	}
	one, err := s.ClaimIdempotent(task.ID, "session", 1, "request-1")
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.ClaimIdempotent(task.ID, "session", 1, "request-1")
	if err != nil {
		t.Fatal(err)
	}
	if one.ID != two.ID || one.Generation != two.Generation {
		t.Fatalf("replay changed assignment: %#v %#v", one, two)
	}
}

func TestObservationRequiresScopedSessionAndPersistsRejectionMetadata(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e, normalizeErr := observe.Normalize("instance", "project", "session", "PostToolUse", "test", []byte("{"), time.Now())
	if normalizeErr == nil || !e.Unsupported || e.Coverage != "rejected_payload" {
		t.Fatalf("rejection not classified: %#v %v", e, normalizeErr)
	}
	if _, _, err = s.RecordObservation(e); err == nil {
		t.Fatal("unbound session accepted")
	}
	if err = s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	id, duplicate, err := s.RecordObservation(e)
	if err != nil || duplicate || id == "" {
		t.Fatalf("rejection was not persisted: %s %v %v", id, duplicate, err)
	}
	_, duplicate, err = s.RecordObservation(e)
	if err != nil || !duplicate {
		t.Fatalf("rejection was not replayable: %v %v", duplicate, err)
	}
}

func TestOutboxSubmissionCanBeReconciledAsDeliveredUnknown(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	_, _, assignment, err := s.CreateCanary("project", "session")
	if err != nil {
		t.Fatal(err)
	}
	outboxID, err := s.QueueTaskDirective(assignment, "project")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxSubmittedUnknown(outboxID, "queued-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxState(outboxID, "DELIVERED_UNKNOWN"); err != nil {
		t.Fatalf("submitted outbox could not be reconciled: %v", err)
	}
}

func TestOutboxSubmissionWaitsForConcurrentWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	_, _, assignment, err := s.CreateCanary("project", "session")
	if err != nil {
		t.Fatal(err)
	}
	outbox, err := s.QueueTaskDirective(assignment, "project")
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	writer, err := other.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.Exec(`UPDATE runtime_state SET value=value WHERE key='dispatch_mode'`); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		result <- s.SetOutboxSubmittedUnknown(outbox, "queued-once")
	}()
	<-started
	select {
	case err := <-result:
		t.Fatalf("receipt persistence returned while another writer held the database: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	status, err := s.DirectiveStatus("project", assignment, outbox)
	if err != nil || status["state"] != "SUBMITTED_UNKNOWN" || status["queued_message_id"] != "queued-once" {
		t.Fatalf("exact receipt not retained: %+v, %v", status, err)
	}
	if err := s.SetOutboxSubmittedUnknown(outbox, "different-receipt"); err == nil {
		t.Fatal("an already submitted directive accepted a replacement receipt")
	}
}

func TestReconcileReportIsReadOnlyAndBounded(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	_, _, assignment, err := s.CreateCanary("project", "session")
	if err != nil {
		t.Fatal(err)
	}
	outboxID, err := s.QueueTaskDirective(assignment, "project")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxSubmittedUnknown(outboxID, "queued-1"); err != nil {
		t.Fatal(err)
	}
	report, err := s.ReconcileReport("project", filepath.Join(t.TempDir(), "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	if report["read_only"] != true || report["action"] != "MANUAL_RECONCILE_REQUIRED" {
		t.Fatalf("unexpected report: %#v", report)
	}
	if report["pending_outbox"].(int) < 1 {
		t.Fatalf("pending effects were not surfaced: %#v", report)
	}
	if report["unknown_outbox"].(int) != 0 {
		t.Fatalf("submitted effect should not be unknown: %#v", report)
	}
	if err := s.SetOutboxState(outboxID, "UNKNOWN"); err != nil {
		t.Fatal(err)
	}
	report, err = s.ReconcileReport("project", "")
	if err != nil {
		t.Fatal(err)
	}
	if report["action"] != "MANUAL_RECONCILE_REQUIRED" || report["unknown_outbox"].(int) != 1 {
		t.Fatalf("unknown effect was not surfaced: %#v", report)
	}
}

func TestOpenReadOnlyDoesNotCreateMissingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenReadOnly(path); err == nil {
		t.Fatal("missing database unexpectedly opened")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read-only open created database: %v", err)
	}
}

func TestReconcileReportRejectsMixedProjectDatabase(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, project := range []string{"project-a", "project-b"} {
		mission := core.Mission{ProjectID: project, MissionID: core.NewID(), Objective: "mixed", Authority: "fixture", PolicyVersion: 1}
		task := core.Task{ID: core.NewID(), MissionID: mission.MissionID, Objective: "mixed", RequiredGate: "G-TEST", Version: 1}
		if err := s.Admit(mission, task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ReconcileReport("project-a", ""); err == nil {
		t.Fatal("mixed-project database was not rejected")
	}
}

func TestClaimAndQueueTaskDirectiveIsAtomicAndIdempotencyFenced(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	mission := core.Mission{ProjectID: "project", MissionID: core.NewID(), Objective: "bounded", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: mission.MissionID, Objective: "bounded implementation", RequiredGate: "G-TEST", Version: 1}
	if err := s.Admit(mission, task); err != nil {
		t.Fatal(err)
	}
	assignment, outboxID, objective, err := s.ClaimAndQueueTaskDirective(task.ID, "session", "project", 1, "reconcile-1")
	if err != nil || assignment.ID == "" || outboxID == "" || objective != task.Objective {
		t.Fatalf("atomic claim/queue failed: %+v %s %s %v", assignment, outboxID, objective, err)
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(task.ID, "session", "project", 1, "reconcile-1"); err == nil {
		t.Fatal("replayed reconcile request was accepted")
	}
	status, err := s.StatusForProject(task.ID, "project")
	if err != nil || status["state"] != core.Assigned {
		t.Fatalf("task state was not fenced after queue: %#v %v", status, err)
	}
}

func TestRoleFencesReconcileAndClaim(t *testing.T) {
	s, err := Open(t.TempDir() + "\\roles.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProjectRole("implementation-session", "project", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("reviewer-session", "project", core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTaskForRole("project", "bounded implementation", "IMPLEMENTATION", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := s.ReadyTasksForSession("project", "reviewer-session", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ready) != 0 {
		t.Fatalf("reviewer saw implementation task: %#v", ready)
	}
	if _, err := s.ClaimIdempotentForProject(task.ID, "project", "reviewer-session", 1, "wrong-role"); err == nil || !strings.Contains(err.Error(), "cannot claim task requiring") {
		t.Fatalf("reviewer claim unexpectedly succeeded: %v", err)
	}
	a, err := s.ClaimIdempotentForProject(task.ID, "project", "implementation-session", 1, "right-role")
	if err != nil {
		t.Fatal(err)
	}
	if a.SessionID != "implementation-session" {
		t.Fatalf("unexpected assignment: %#v", a)
	}
}

func TestRoleMigrationDefaultsLegacyRecordsToCoordinator(t *testing.T) {
	dbPath := t.TempDir() + "\\legacy.db"
	db, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE sessions (id TEXT PRIMARY KEY, project_id TEXT, status TEXT NOT NULL, created_at TEXT NOT NULL); CREATE TABLE tasks (id TEXT PRIMARY KEY, mission_id TEXT NOT NULL, objective TEXT NOT NULL, state TEXT NOT NULL, version INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 0, required_gate TEXT NOT NULL, created_at TEXT NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if role, err := s.SessionRole("project", "missing"); err == nil || role != "" {
		t.Fatalf("missing session unexpectedly resolved: %q %v", role, err)
	}
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	role, err := s.SessionRole("project", "session")
	if err != nil || role != core.RoleCoordinator {
		t.Fatalf("legacy default role=%q err=%v", role, err)
	}
}

func TestProvisionalSessionCanRouteButDoesNotDowngradeEnrollment(t *testing.T) {
	s, err := Open(t.TempDir() + "\\provisional.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, _, err := s.RegisterProvisionalSession("fresh-worker", "project", "worker"); err != nil {
		t.Fatal(err)
	}
	role, err := s.SessionRole("project", "fresh-worker")
	if err != nil || role != core.RoleImplementation {
		t.Fatalf("provisional role=%q err=%v", role, err)
	}
	if got, err := s.EnrolledSessionForRole("project", core.RoleImplementation); err != nil || got != "fresh-worker" {
		t.Fatalf("provisional route=%q err=%v", got, err)
	}
	if _, _, err := s.RegisterProvisionalSession("fresh-worker", "project", core.RoleCoordinator); err == nil {
		t.Fatal("provisional role change was accepted")
	}
	if _, err := s.NativeDispatchSessionForRole("project", core.RoleImplementation); err == nil {
		t.Fatal("provisional registration became a native dispatch route")
	}
	_, task, err := s.AdmitProjectTaskForRole("project", "bounded task", "IMPLEMENTATION", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(task.ID, "fresh-worker", "project", 1, "native-route"); err == nil {
		t.Fatal("provisional registration was allowed to create a native directive")
	}
	if _, err := s.ClaimIdempotentForProject(task.ID, "project", "fresh-worker", 1, "cooperative-claim"); err != nil {
		t.Fatalf("cooperative claim was not preserved: %v", err)
	}
	if err := s.EnrollSessionForProjectRole("fresh-worker", "project", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RegisterProvisionalSession("fresh-worker", "project", core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	role, err = s.SessionRole("project", "fresh-worker")
	if err != nil || role != core.RoleImplementation {
		t.Fatalf("enrolled role was downgraded: %q %v", role, err)
	}
	if status, role, err := s.RegisterProvisionalSession("fresh-coordinator", "project", core.RoleCoordinator); err != nil || status != core.SessionProvisional || role != core.RoleCoordinator {
		t.Fatalf("provisional coordinator registration failed: %s %s %v", status, role, err)
	}
	if _, _, err := s.RegisterProvisionalSession("second-coordinator", "project", core.RoleCoordinator); err == nil {
		t.Fatal("second provisional coordinator registration was accepted")
	}
}

func TestRoleRoutingPrefersNewestProvisionalWorker(t *testing.T) {
	s, err := Open(t.TempDir() + "\\provisional-routing.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, _, err := s.RegisterProvisionalSession("stale-acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RegisterProvisionalSession("fresh-acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET created_at=? WHERE id=?`, "2000-01-01T00:00:00Z", "stale-acquisition"); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireSession("project", "stale-acquisition"); err != nil {
		t.Fatal(err)
	}
	got, err := s.EnrolledSessionForRole("project", core.RoleAcquisition)
	if err != nil || got != "fresh-acquisition" {
		t.Fatalf("routing did not select fresh provisional worker: got=%q err=%v", got, err)
	}
}

func TestRoleRoutingSelectsNewestWhenOlderProvisionalRemains(t *testing.T) {
	s, err := Open(t.TempDir() + "\\provisional-routing-live.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, _, err := s.RegisterProvisionalSession("older-acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RegisterProvisionalSession("newer-acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE sessions SET created_at=? WHERE id=?`, "2000-01-01T00:00:00Z", "older-acquisition"); err != nil {
		t.Fatal(err)
	}
	got, err := s.EnrolledSessionForRole("project", core.RoleAcquisition)
	if err != nil || got != "newer-acquisition" {
		t.Fatalf("routing selected stale provisional worker: got=%q err=%v", got, err)
	}
}

func TestRoleRoutingPrefersEnrolledOverProvisional(t *testing.T) {
	s, err := Open(t.TempDir() + "\\enrolled-routing.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.EnrollSessionForProjectRole("enrolled-acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RegisterProvisionalSession("fresh-acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	got, err := s.EnrolledSessionForRole("project", core.RoleAcquisition)
	if err != nil || got != "enrolled-acquisition" {
		t.Fatalf("routing did not preserve enrolled precedence: got=%q err=%v", got, err)
	}
}

func TestRecoverStaleNativeAssignmentQuarantinesAndHolds(t *testing.T) {
	s, err := Open(t.TempDir() + "\\recovery.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("worker", "project"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("project", "stale work", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := s.ClaimAndQueueTaskDirective(task.ID, "worker", "project", 1, "recovery-test")
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.RecoverStaleAssignment("project", task.ID, a.Generation, "operator confirmed old worker stopped")
	if err != nil {
		t.Fatal(err)
	}
	if result["state"] != core.Blocked || result["assignment_state"] != "QUARANTINED" || result["unknown_outbox"] != 1 {
		t.Fatalf("unexpected recovery: %#v", result)
	}
	if got := result["native_effect"]; got != (nativeRecoveryEffect{OutboxID: outbox, State: "UNKNOWN", AssignmentID: a.ID, Generation: a.Generation}) {
		t.Fatalf("recovery did not identify the exact native effect: %+v", got)
	}
	status, err := s.StatusForProject(task.ID, "project")
	if err != nil {
		t.Fatal(err)
	}
	if blocker, ok := status["blocker"].(*TaskBlocker); !ok || blocker.Cause != nativeRecoveryCause || !strings.Contains(blocker.Detail, outbox) {
		t.Fatalf("readback did not surface the repair hold: %+v", status)
	}
	report, err := s.ReconcileReport("project", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if report["unknown_outbox"].(int) != 1 {
		t.Fatalf("directive was not marked unknown: %#v", report)
	}
	ready, err := s.ReadyTasksForSession("project", "worker", 1)
	if err != nil || len(ready) != 0 {
		t.Fatalf("repair-held task was visible for claim: %#v %v", ready, err)
	}
	if _, err := s.ClaimIdempotentForProject(task.ID, "project", "worker", 3, "recovery-reclaim"); err == nil {
		t.Fatal("repair-held task was claimed")
	}
	if _, err := s.UnblockTask("project", task.ID, 3, "a generic unblock must not authorize repair"); !errors.Is(err, errNativeRepairRequired) {
		t.Fatalf("generic unblock did not reject native history: %v", err)
	}
}

func TestAssignmentWriterIdentityAndHeartbeatAreBounded(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "writer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProjectRole("worker", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTaskForRole("project", "writer identity", "ACQUISITION", core.RoleAcquisition)
	if err != nil {
		t.Fatal(err)
	}
	writer := WriterIdentity{RuntimeID: "runtime-1", ProcessID: 1234, ProcessStartedAt: "2026-12-08T00:00:00Z"}
	a, err := s.ClaimIdempotentForProjectWithWriter(task.ID, "project", "worker", 1, "writer-claim", writer)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.AssignmentWriterStatus("project", task.ID, a.Generation)
	if err != nil || status["writer_registered"] != true || status["process_id"] != 1234 || status["liveness"] != "UNVERIFIED_PROCESS" {
		t.Fatalf("unexpected writer status: %#v %v", status, err)
	}
	if _, err := s.TouchAssignmentWriter("project", task.ID, a.ID, a.Generation, "worker", WriterIdentity{RuntimeID: "wrong", ProcessID: 1234, ProcessStartedAt: writer.ProcessStartedAt}); err == nil {
		t.Fatal("mismatched writer heartbeat was accepted")
	}
	heartbeat, err := s.TouchAssignmentWriter("project", task.ID, a.ID, a.Generation, "worker", writer)
	if err != nil || heartbeat["liveness"] != "OBSERVED_RUNTIME" {
		t.Fatalf("valid heartbeat failed: %#v %v", heartbeat, err)
	}
}

func TestAssignmentWriterStatusSurfacesMissingIdentityWithoutAuthorizingRecovery(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "writer-missing.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("worker", "project"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("project", "legacy writer", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Claim(task.ID, "worker", 1)
	if err != nil {
		t.Fatal(err)
	}
	status, err := s.AssignmentWriterStatus("project", task.ID, a.Generation)
	if err != nil || status["writer_registered"] != false || status["liveness"] != "UNKNOWN" || status["recovery_authorized"] != false {
		t.Fatalf("missing writer identity was not fail-closed: %#v %v", status, err)
	}
}

func TestCommittedClaimSurvivesRestartBeforeNativeReceipt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		s.Close()
		t.Fatal(err)
	}
	mission := core.Mission{ProjectID: "project", MissionID: core.NewID(), Objective: "restart", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: mission.MissionID, Objective: "restart before receipt", RequiredGate: "G-TEST", Version: 1}
	if err := s.Admit(mission, task); err != nil {
		s.Close()
		t.Fatal(err)
	}
	if _, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, "session", "project", 1, "restart-reconcile"); err != nil || outboxID == "" {
		s.Close()
		t.Fatalf("claim did not commit: %s %v", outboxID, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	status, err := s.StatusForProject(task.ID, "project")
	if err != nil || status["state"] != core.Assigned {
		t.Fatalf("assignment was lost after restart: %#v %v", status, err)
	}
	report, err := s.ReconcileReport("project", "")
	if err != nil || report["pending_outbox"].(int) < 1 {
		t.Fatalf("pending external effect was not surfaced after restart: %#v %v", report, err)
	}
	if _, _, _, err := s.ClaimAndQueueTaskDirective(task.ID, "session", "project", 1, "restart-reconcile"); err == nil {
		t.Fatal("restart replay was allowed to create a duplicate assignment")
	}
}

func TestDirectiveDeliveryAcknowledgmentFencesAndPersistsReceipt(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProjectRole("acquisition", "project", core.RoleAcquisition); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTaskForRole("project", "bounded acquisition", "ACQUISITION", core.RoleAcquisition)
	if err != nil {
		t.Fatal(err)
	}
	a, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, "acquisition", "project", 1, "delivery-ack")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxSubmittedUnknown(outboxID, "queued-1"); err != nil {
		t.Fatal(err)
	}
	first, err := s.AcknowledgeDirectiveDelivery("project", task.ID, a.ID, a.Generation, "acquisition", outboxID, "queued-1", "sha256:receipt", "receipt-1")
	if err != nil || first["state"] != "DELIVERED" {
		t.Fatal(err)
	}
	replay, err := s.AcknowledgeDirectiveDelivery("project", task.ID, a.ID, a.Generation, "acquisition", outboxID, "queued-1", "sha256:receipt", "receipt-1")
	if err != nil || replay["outbox_id"] != outboxID {
		t.Fatalf("identical delivery acknowledgment did not replay: %#v %v", replay, err)
	}
	if _, err := s.AcknowledgeDirectiveDelivery("project", task.ID, a.ID, a.Generation, "acquisition", outboxID, "queued-1", "sha256:other", "receipt-1"); err == nil {
		t.Fatal("conflicting delivery acknowledgment replay was accepted")
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM outbox WHERE id=?`, outboxID).Scan(&state); err != nil || state != "DELIVERED" {
		t.Fatalf("receipt did not persist delivered state: %q %v", state, err)
	}
}

func TestDirectiveDeliveryAcknowledgmentRejectsMismatchedReceipt(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "delivery-mismatch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("project", "bounded task", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	a, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, "session", "project", 1, "delivery-mismatch")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxSubmittedUnknown(outboxID, "queued-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcknowledgeDirectiveDelivery("project", task.ID, a.ID, a.Generation, "other-session", outboxID, "queued-1", "sha256:receipt", "receipt-mismatch"); err == nil {
		t.Fatal("mismatched session receipt was accepted")
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM outbox WHERE id=?`, outboxID).Scan(&state); err != nil || state != "SUBMITTED_UNKNOWN" {
		t.Fatalf("mismatched receipt changed outbox: %q %v", state, err)
	}
}

func TestAcceptForSessionFencesAndTransitionsTask(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.EnrollSessionForProject("session", "project"); err != nil {
		t.Fatal(err)
	}
	_, task, assignment, err := s.CreateCanary("project", "session")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CheckpointForSession("project", assignment, `{"progress":"complete"}`); err != nil {
		t.Fatal(err)
	}
	evidenceID, err := s.SubmitEvidenceForSession("project", assignment, "CANARY", "OBSERVED", "PASS", "sha256:canary")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AcceptForSession("project", assignment, evidenceID); err != nil {
		t.Fatal(err)
	}
	status, err := s.StatusForProject(task.ID, "project")
	if err != nil || status["state"] != core.Accepted {
		t.Fatalf("task was not accepted: %#v %v", status, err)
	}
}
