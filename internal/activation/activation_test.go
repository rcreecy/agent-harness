package activation

import (
	"os"
	"path/filepath"
	"testing"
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
	p := PreflightReport(m)
	if p.Ready || len(p.Checks) < 5 {
		t.Fatalf("preflight should remain blocked on native/scheduler evidence: %+v", p)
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
