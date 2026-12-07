package activation

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"agent-harness/internal/observe"
	"agent-harness/internal/store"
)

func TestSetupSelfEnrollApproveAndPreflight(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	if m.DispatchMode != "MANUAL" || m.ProjectID == "" || m.StateRoot == "" || m.ArtifactRoot == "" {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	e, err := SelfEnroll(m, "native-session", "coordinator")
	if err != nil || e.Status != "PENDING" || e.Code == "" {
		t.Fatalf("unexpected enrollment: %+v %v", e, err)
	}
	m, approved, err := Approve(m, e.Code)
	if err != nil || approved.Status != "APPROVED" || m.CoordinatorSession != "native-session" {
		t.Fatalf("approval failed: %+v %v %+v", m, approved, err)
	}
	if _, _, err := Approve(m, e.Code); err != nil {
		t.Fatalf("approved enrollment replay was not idempotent: %v", err)
	}
	p := PreflightReport(m)
	if p.Ready || len(p.Checks) < 5 {
		t.Fatalf("preflight should remain blocked on native/scheduler evidence: %+v", p)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	event, err := observe.Normalize("instance", m.ProjectID, "native-session", "UserPromptSubmit", "codex", []byte(`{"turn_id":"t1"}`), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.RecordObservation(event); err != nil {
		t.Fatalf("approved enrollment was not synced to hook store: %v", err)
	}
}

func TestActivationRequiresConfirmationAndReadyPreflight(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Activate(m, "canary", false); err == nil {
		t.Fatal("activation without confirmation succeeded")
	}
	if _, err := Activate(m, "canary", true); err == nil {
		t.Fatal("activation without passing preflight succeeded")
	}
}

func TestPreflightBecomesReadyOnlyWithRecordedEvidence(t *testing.T) {
	base := t.TempDir()
	m := Manifest{ProjectID: "project", ProjectRoot: base, StateRoot: base, ArtifactRoot: base, DispatchMode: "MANUAL", CoordinatorSession: "session", ApprovedSessions: []string{"session"}, RollbackOwner: "operator;procedure=pause", NativeDelivery: "PASS", Scheduler: "PASS"}
	p := PreflightReport(m)
	if !p.Ready {
		t.Fatalf("recorded evidence should make preflight ready: %+v", p)
	}
}

func TestPreflightRequiresRollbackAuthority(t *testing.T) {
	m := Manifest{ProjectRoot: t.TempDir(), StateRoot: t.TempDir(), ArtifactRoot: t.TempDir(), CoordinatorSession: "session", ApprovedSessions: []string{"session"}, NativeDelivery: "PASS", Scheduler: "PASS"}
	p := PreflightReport(m)
	if p.Ready {
		t.Fatal("preflight passed without rollback authority")
	}
	m.RollbackOwner = "operator via authenticated chat;procedure=pause and restore separately"
	p = PreflightReport(m)
	if !p.Ready {
		t.Fatalf("preflight did not pass with rollback authority: %#v", p)
	}
}

func TestPauseFencesStoreClaims(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("session", m.ProjectID); err != nil {
		db.Close()
		t.Fatal(err)
	}
	_, task, err := db.AdmitProjectTask(m.ProjectID, "pause fencing", "IMPLEMENTATION")
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	paused, err := Pause(m)
	if err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ClaimIdempotentForProject(task.ID, m.ProjectID, "session", 1, "paused-claim"); err == nil {
		t.Fatal("claim succeeded while dispatch was paused")
	}
	report, err := db.ReconcileReport(m.ProjectID, m.ArtifactRoot)
	if err != nil || report["dispatch_mode"] != "PAUSED" {
		t.Fatalf("pause was not durable: %#v %v", report, err)
	}
	pausedRevision := paused.Revision
	paused, err = Pause(paused)
	if err != nil || paused.Revision != pausedRevision {
		t.Fatalf("repeated pause was not idempotent: %+v %v", paused, err)
	}
}

func TestLoadRecoversPausedRuntimeOverStaleManifest(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PauseDispatch(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(root)
	if err != nil || loaded.DispatchMode != "PAUSED" {
		t.Fatalf("paused runtime was not recovered: %+v %v", loaded, err)
	}
}

func TestActivateCannotOverridePausedRuntime(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	if err := os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata")); err != nil {
		t.Fatal(err)
	}
	m, err := Setup(root, "dogfood")
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PauseDispatch(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	m.CoordinatorSession = "session"
	m.ApprovedSessions = []string{"session"}
	m.RollbackOwner = "operator;procedure=pause"
	m.NativeDelivery = "PASS"
	m.Scheduler = "PASS"
	m.CanaryVerified = true
	m.CanaryScheduleID = "schedule"
	m.CanaryEvidence = "native-session:session;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule"
	if _, err := Activate(m, "dispatch", true); err == nil {
		t.Fatal("activation over paused runtime succeeded")
	}
}

func TestCanaryEvidenceRequiresExactBinding(t *testing.T) {
	m := Manifest{CoordinatorSession: "session", CanaryScheduleID: "schedule"}
	if validCanaryEvidence(m, "native-session:;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule") {
		t.Fatal("empty native session was accepted")
	}
	if !validCanaryEvidence(m, "native-session:session;marker=AGENT_HARNESS_CANARY_OK;schedule:schedule") {
		t.Fatal("valid canary evidence was rejected")
	}
}

func TestSetupRejectsConflictingExistingRegistration(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "one", "project")
	other := filepath.Join(base, "two", "project")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(other, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	if _, err := Setup(root, "dogfood"); err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(other, "dogfood"); err == nil {
		t.Fatal("conflicting registration was accepted")
	}
}

func TestBootstrapIsIdempotentAndDoesNotOverwriteConfig(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "project")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	old := os.Getenv("LOCALAPPDATA")
	defer os.Setenv("LOCALAPPDATA", old)
	_ = os.Setenv("LOCALAPPDATA", filepath.Join(base, "localappdata"))
	first, err := Bootstrap(root, "dogfood")
	if err != nil || first.Config != "CREATED" {
		t.Fatalf("bootstrap failed: %+v %v", first, err)
	}
	second, err := Bootstrap(root, "dogfood")
	if err != nil || second.Config != "EXISTS" {
		t.Fatalf("bootstrap was not idempotent: %+v %v", second, err)
	}
	if err := os.WriteFile(first.ConfigPath, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Bootstrap(root, "dogfood"); err == nil {
		t.Fatal("bootstrap overwrote conflicting project config")
	}
}
