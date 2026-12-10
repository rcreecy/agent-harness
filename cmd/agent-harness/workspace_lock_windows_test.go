package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWorkspaceGitLockedFilePreservesObligation(t *testing.T) {
	f := newWorkspaceFixture(t)
	w := f.prepare(t, "windows-open-file")
	name, err := windows.UTF16PtrFromString(filepath.Join(w.Directory, "verified artifact.txt"))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	retry := f.workspace(t, "retire", "--id", w.ID, "--confirm")
	if retry.State != "CLEANUP_RETRY" || retry.Attempts != 1 || retry.RetryAt == "" {
		t.Fatalf("locked file did not yield a durable deferred cleanup: %+v", retry)
	}
	if now := f.workspace(t, "reconcile", "--id", w.ID); now.Attempts != retry.Attempts || now.State == "REMOVED" {
		t.Fatalf("reconcile spent a retry before backoff or falsely reported removal: %+v", now)
	}
	if _, err := os.Stat(w.Directory); err != nil {
		t.Fatalf("locked workspace directory should remain observable: %v", err)
	}
	t.Logf("Windows open handle left workspace %s in %s, attempts %d", w.ID, retry.State, retry.Attempts)
}
