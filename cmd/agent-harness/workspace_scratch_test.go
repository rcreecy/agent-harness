package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"agent-harness/internal/nativecontrol"
)

func TestScratchDirectoryLifecycle(t *testing.T) {
	f := newWorkspaceFixture(t)
	project := f.binding.Manifest.ProjectID
	prepare := func(request string) []string {
		return []string{"--mission", f.mission, "--workspace-root", f.parent, "--request-id", request, "--confirm"}
	}
	w := f.workspace(t, "prepare-scratch", prepare("scratch")...)
	if w.Strategy != "SCRATCH_DIRECTORY" || w.State != "READY" || w.AdminID == "" || w.BaseRevision != "" {
		t.Fatalf("scratch directory was not bound: %+v", w)
	}
	if replay := f.workspace(t, "prepare-scratch", prepare("scratch")...); replay != w {
		t.Fatalf("replay changed scratch identity: %+v", replay)
	}
	if removed := f.workspace(t, "retire", "--id", w.ID, "--confirm"); removed.State != "REMOVED" || removed.Attempts != 1 {
		t.Fatalf("scratch removal was not confirmed: %+v", removed)
	}
	if _, err := os.Lstat(w.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty directory remains: %v", err)
	}
	dirty := f.workspace(t, "prepare-scratch", prepare("dirty")...)
	child := filepath.Join(dirty.Directory, "keeper")
	if err := os.WriteFile(child, []byte("unpreserved data"), 0600); err != nil {
		t.Fatal(err)
	}
	if status := f.workspace(t, "retire", "--id", dirty.ID, "--confirm"); status.State != "QUARANTINED" || status.Attempts != 0 {
		t.Fatalf("populated directory did not quarantine before removal: %+v", status)
	}
	if data, err := os.ReadFile(child); err != nil || string(data) != "unpreserved data" {
		t.Fatalf("quarantine changed the unpreserved data: %q, %v", data, err)
	}
	interrupted, err := f.db.ReserveScratchDirectory(project, f.mission, "", f.repo, f.parent, "interrupted")
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err = f.db.TransitionWorkspace(interrupted, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(interrupted.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	if result := f.workspace(t, "reconcile", "--id", interrupted.ID); result.State != "QUARANTINED" || result.AdminID != "" {
		t.Fatalf("interrupted provisioning adopted an unknown identity: %+v", result)
	}
	if _, err := os.Stat(interrupted.Directory); err != nil {
		t.Fatalf("interrupted provisioning removed the ambiguous directory: %v", err)
	}
	named := f.workspace(t, "prepare-scratch", prepare("named-stream")...)
	stream := named.Directory + ":fixture"
	if err := os.WriteFile(stream, []byte("stream data"), 0600); err != nil {
		t.Fatal(err)
	}
	if result := f.workspace(t, "retire", "--id", named.ID, "--confirm"); result.State != "QUARANTINED" {
		t.Fatalf("alternate data stream failed to prevent retirement: %+v", result)
	}
	if contents, err := os.ReadFile(stream); err != nil || string(contents) != "stream data" {
		t.Fatalf("alternate data stream was lost: %q, %v", contents, err)
	}
	if err := nativecontrol.RemoveEmptyDirectory(interrupted.Directory, w.AdminID, func() error { return nil }); err == nil {
		t.Fatal("native removal accepted a different identity")
	}
	late := f.workspace(t, "prepare-scratch", prepare("late-child")...)
	lateChild := filepath.Join(late.Directory, "late.txt")
	var wrote bool
	err = nativecontrol.RemoveEmptyDirectory(late.Directory, late.AdminID, func() error {
		if err := os.WriteFile(lateChild, []byte("new child"), 0600); err != nil {
			return err
		}
		wrote = true
		return nil
	})
	if err == nil || !wrote {
		t.Fatalf("could not verify kernel rejection of a late child: %v, child created %t", err, wrote)
	}
	if data, err := os.ReadFile(lateChild); err != nil || string(data) != "new child" {
		t.Fatalf("handle-based removal lost a late child: %q, %v", data, err)
	}
}
