package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBaseSnapshotCleanupRequiresRetainedCommit(t *testing.T) {
	f := newWorkspaceFixture(t)
	unretained := fixtureGitRun(t, f.git, f.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"commit-tree", f.base+"^{tree}", "-m", "Unretained snapshot fixture")
	g := committedArtifactGit{executable: f.git, root: f.repo}
	err := withRetainedSnapshotBase(g, unretained, func(func() error) error {
		t.Fatal("cleanup may not run for an unretained commit")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "remain reachable from a local branch") {
		t.Fatalf("base snapshot cleanup did not fence an unretained exact revision: %v", err)
	}
}

func TestSnapshotPreviewIdentifiesEmptyRootAfterRecordedCleanup(t *testing.T) {
	f := newWorkspaceFixture(t)
	w := f.workspace(t, "prepare-snapshot", "--mission", f.mission, "--workspace-root", f.parent,
		"--base", f.base, "--request-id", "cleanup-preview", "--confirm")
	git := committedArtifactGit{executable: f.git, root: f.repo}
	expect := func(want string) {
		t.Helper()
		got, err := previewRevisionSnapshot(git, w)
		if err != nil || got != want {
			t.Fatalf("preview = %q, %v, want %q", got, err, want)
		}
	}
	const file = "verified artifact.txt"
	if err := os.Remove(filepath.Join(w.Directory, file)); err != nil {
		t.Fatal(err)
	}
	expect("SNAPSHOT_CONTENTS_UNCONFIRMED")
	var err error
	w, err = f.db.TransitionWorkspace(w, "CLEANUP_PENDING", w.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	w, err = f.db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "fixture: directory remained after file removal")
	if err != nil {
		t.Fatal(err)
	}
	expect("EMPTY_SNAPSHOT_AFTER_CLEANUP")
	if err := os.WriteFile(filepath.Join(w.Directory, "foreign.txt"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	expect("SNAPSHOT_CONTENTS_UNCONFIRMED")
	if err := os.Rename(w.Directory, filepath.Join(f.parent, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(w.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	expect("SNAPSHOT_DIRECTORY_IDENTITY_UNCONFIRMED")
	if got, err := f.db.Workspace(w.ProjectID, w.ID); err != nil || got != w {
		t.Fatalf("preview changed cleanup state: %+v, %v", got, err)
	}
}

func TestWorkspaceRevisionSnapshotLifecycle(t *testing.T) {
	f := newWorkspaceFixture(t)
	prepare := func(request string) []string {
		return []string{"--mission", f.mission, "--workspace-root", f.parent, "--base", f.base, "--request-id", request, "--confirm"}
	}
	gitList := fixtureGitRun(t, f.git, f.repo, "worktree", "list", "--porcelain")
	const file = "verified artifact.txt"
	if err := os.WriteFile(filepath.Join(f.repo, file), []byte("uncommitted checkout data"), 0600); err != nil {
		t.Fatal(err)
	}
	clean := f.workspace(t, "prepare-snapshot", prepare("clean")...)
	if clean.Strategy != "READ_ONLY_SNAPSHOT" || clean.State != "READY" || clean.AdminID == "" {
		t.Fatalf("snapshot did not become ready with exact ownership: %+v", clean)
	}
	if content, err := os.ReadFile(filepath.Join(clean.Directory, file)); err != nil || string(content) != "committed result\n" {
		t.Fatalf("snapshot did not contain the exact revision: %q, %v", content, err)
	}
	if replay := f.workspace(t, "prepare-snapshot", prepare("clean")...); replay != clean {
		t.Fatalf("snapshot replay changed: %+v", replay)
	}
	if err := runWorkspace("prepare", append([]string{"--project-root", f.repo, "--git", f.git}, prepare("clean")...), &bytes.Buffer{}); err == nil {
		t.Fatal("same request ID changed workspace strategy")
	}
	if preview := f.run(t, "preview", "--id", clean.ID); !bytes.Contains(preview.Bytes(), []byte("\"cleanup\":\"ELIGIBLE\"")) {
		t.Fatalf("snapshot cleanup did not preview: %s", preview.String())
	}
	retired := f.workspace(t, "retire", "--id", clean.ID, "--confirm")
	if retired.State != "REMOVED" || retired.Attempts != 1 {
		t.Fatalf("unexpected retirement: %+v", retired)
	}
	if _, err := os.Lstat(clean.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unconfirmed physical removal: %v", err)
	}
	dirty := f.workspace(t, "prepare-snapshot", prepare("dirty")...)
	if err := os.WriteFile(filepath.Join(dirty.Directory, "valuable.tmp"), []byte("preserve this"), 0600); err != nil {
		t.Fatal(err)
	}
	if status := f.workspace(t, "retire", "--id", dirty.ID, "--confirm"); status.State != "QUARANTINED" {
		t.Fatalf("unpreserved snapshot file did not quarantine: %+v", status)
	}
	if data, err := os.ReadFile(filepath.Join(dirty.Directory, "valuable.tmp")); err != nil || string(data) != "preserve this" {
		t.Fatalf("quarantined bytes changed: %q, %v", data, err)
	}
	replaced := f.workspace(t, "prepare-snapshot", prepare("replaced")...)
	quarantinePath := filepath.Join(f.parent, "original")
	if err := os.Rename(replaced.Directory, quarantinePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(replaced.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(replaced.Directory, file), []byte("committed result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if status := f.workspace(t, "retire", "--id", replaced.ID, "--confirm"); status.State != "QUARANTINED" {
		t.Fatalf("same-byte replacement directory was not quarantined: %+v", status)
	}
	if _, err := os.Lstat(replaced.Directory); err != nil {
		t.Fatalf("unowned replacement directory was removed: %v", err)
	}
	interrupted, err := f.db.ReserveRevisionSnapshot(f.binding.Manifest.ProjectID, f.mission, "", f.repo, f.parent, f.base, "interrupted")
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
	if status := f.workspace(t, "reconcile", "--id", interrupted.ID); status.State != "QUARANTINED" || status.AdminID != "" {
		t.Fatalf("interrupted creation inferred unseen identity: %+v", status)
	}
	if _, err := os.Lstat(interrupted.Directory); err != nil {
		t.Fatalf("unbound snapshot directory was removed: %v", err)
	}
	if err := os.Remove(interrupted.Directory); err != nil {
		t.Fatal(err)
	}
	if status := f.workspace(t, "retire", "--id", interrupted.ID, "--confirm"); status.State != "REMOVED" {
		t.Fatalf("authorized absence did not settle the quarantined snapshot: %+v", status)
	}
	unused, err := f.db.ReserveRevisionSnapshot(f.binding.Manifest.ProjectID, f.mission, "", f.repo, f.parent, f.base, "unused")
	if err != nil {
		t.Fatal(err)
	}
	if status := f.workspace(t, "retire", "--id", unused.ID, "--confirm"); status.State != "REMOVED" {
		t.Fatalf("absent unused reservation did not retire: %+v", status)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "worktree", "list", "--porcelain"); got != gitList {
		t.Fatalf("snapshot changed Git registration: %q", got)
	}
	lastCopy := f.workspace(t, "prepare-snapshot", prepare("last-copy")...)
	oid := fixtureGitRun(t, f.git, f.repo, "rev-parse", f.base+":"+file)
	if err := os.Remove(filepath.Join(f.repo, ".git", "objects", oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	if status := f.workspace(t, "retire", "--id", lastCopy.ID, "--confirm"); status.State != "QUARANTINED" {
		t.Fatalf("snapshot with unavailable source bytes did not quarantine: %+v", status)
	}
	if content, err := os.ReadFile(filepath.Join(lastCopy.Directory, file)); err != nil || string(content) != "committed result\n" {
		t.Fatalf("last copy of exact bytes was lost: %q, %v", content, err)
	}
}
