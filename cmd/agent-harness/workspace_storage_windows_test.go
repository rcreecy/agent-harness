package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func TestManagedDirectoryStorageRequiresRecordedIdentity(t *testing.T) {
	for _, strategy := range []string{"READ_ONLY_SNAPSHOT", "SCRATCH_DIRECTORY", "ARTIFACT_DIRECTORY"} {
		t.Run(strategy, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "workspace")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			identity, err := nativecontrol.SnapshotDirectoryIdentity(root)
			if err != nil {
				t.Fatal(err)
			}
			w := store.Workspace{Strategy: strategy, Directory: root, AdminID: identity}
			if size, err := countManagedWorkspaceFileBytes(t.Context(), w); err != nil || size != 0 {
				t.Fatalf("empty measurement: %d, %v", size, err)
			}
			if err := os.WriteFile(filepath.Join(root, "retained"), []byte("unpreserved"), 0600); err != nil {
				t.Fatal(err)
			}
			w.State = "QUARANTINED"
			if size, err := countManagedWorkspaceFileBytes(t.Context(), w); err != nil || size != 11 {
				t.Fatalf("quarantine measurement: %d, %v", size, err)
			}
			if err := os.Rename(root, root+"-original"); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := countManagedWorkspaceFileBytes(t.Context(), w); err == nil {
				t.Fatal("replacement directory measured")
			}
			w.AdminID = ""
			if _, err := countManagedWorkspaceFileBytes(t.Context(), w); err == nil {
				t.Fatal("unrecorded directory measured")
			}
		})
	}
	if _, err := countManagedWorkspaceFileBytes(t.Context(), store.Workspace{Strategy: "NONE"}); err == nil {
		t.Fatal("unsupported strategy measured")
	}
}

func TestWorkspaceStorageUsesRootedLogicalLengths(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, body := range map[string]string{"plain": "123", filepath.Join("nested", "file"): "45678"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if bytes, err := countWorkspaceFileBytes(t.Context(), root); err != nil || bytes != 8 {
		t.Fatalf("logical size: %d, %v", bytes, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := countWorkspaceFileBytes(canceled, root); err == nil {
		t.Fatal("canceled scan reported a complete measurement")
	}
	link := filepath.Join(root, "external")
	shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if output, err := exec.Command(shell, "/d", "/c", "mklink", "/j", link, t.TempDir()).CombinedOutput(); err != nil {
		t.Skipf("local junction fixture unavailable: %v (%s)", err, output)
	}
	t.Cleanup(func() { _ = os.Remove(link) })
	if _, err := countWorkspaceFileBytes(t.Context(), root); err == nil {
		t.Fatal("scan accepted an indirect entry")
	}
}
