package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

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
