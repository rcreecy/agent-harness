package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

func TestWorkspaceGitLifecycle(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("workspace effect locking is supported on Windows")
	}
	git, repo, base := committedArtifactTestRepository(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if _, err := activation.Bootstrap(repo, "disposable"); err != nil {
		t.Fatal(err)
	}
	binding, err := activation.BindCoordinator(repo)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mission, _, err := db.AdmitProjectTask(binding.Manifest.ProjectID, "Disposable workspace fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const contents = "retain this ignored data"
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("valuable.cache\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(op string, args ...string) bytes.Buffer {
		t.Helper()
		var output bytes.Buffer
		if err := runWorkspace(op, append([]string{"--project-root", repo, "--git", git}, args...), &output); err != nil {
			t.Fatal(err)
		}
		return output
	}
	workspace := func(op string, args ...string) store.Workspace {
		t.Helper()
		response := run(op, args...)
		var w store.Workspace
		if err := json.Unmarshal(response.Bytes(), &w); err != nil || w.ID == "" {
			t.Fatalf("invalid workspace response %q: %v", response.String(), err)
		}
		return w
	}
	prepare := func(request string) store.Workspace {
		t.Helper()
		w := workspace("prepare", "--mission", mission.MissionID, "--workspace-root", parent, "--base", base, "--request-id", request, "--confirm")
		if w.State != "READY" || w.AdminID != w.ID {
			t.Fatalf("unexpected provision: %+v", w)
		}
		return w
	}
	dirty := prepare("dirty")
	clean := prepare("clean")
	hidden := prepare("hidden-change")
	metadata := prepare("extra-metadata")
	stream := prepare("alternate-data")
	if replay := prepare("clean"); replay != clean {
		t.Fatalf("prepare did not replay: %+v vs %+v", replay, clean)
	}
	fixtureGitRun(t, git, hidden.Directory, "update-index", "--assume-unchanged", "--", "verified artifact.txt")
	if err := os.WriteFile(filepath.Join(hidden.Directory, "verified artifact.txt"), []byte("changed hidden bytes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := workspace("retire", "--id", hidden.ID, "--confirm"); w.State != "QUARANTINED" || w.Reason != "TRACKED_CONTENT_DIFFERS_FROM_BASE" {
		t.Fatalf("retirement missed hidden tracked change: %+v", w)
	}
	adminExtra := filepath.Join(repo, ".git", "worktrees", metadata.AdminID, "CHERRY_PICK_HEAD")
	if err := os.WriteFile(adminExtra, []byte(base+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if w := workspace("retire", "--id", metadata.ID, "--confirm"); w.State != "QUARANTINED" || w.Reason != "UNPRESERVED_ADMINISTRATIVE_STATE" {
		t.Fatalf("retirement missed unpreserved metadata: %+v", w)
	}
	alternate := filepath.Join(stream.Directory, "verified artifact.txt") + ":fixture"
	if err := os.WriteFile(alternate, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	if w := workspace("retire", "--id", stream.ID, "--confirm"); w.State != "QUARANTINED" || w.Reason != "UNPRESERVED_FILES" {
		t.Fatalf("retirement missed named data stream: %+v", w)
	}
	if after, err := os.ReadFile(alternate); err != nil || string(after) != contents {
		t.Fatalf("named stream was lost: %q, %v", after, err)
	}
	value := filepath.Join(dirty.Directory, "valuable.cache")
	if err := os.WriteFile(value, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(parent, "foreign")
	fixtureGitRun(t, git, repo, "worktree", "add", "--detach", foreign, base)
	result := run("preview", "--id", dirty.ID)
	if !bytes.Contains(result.Bytes(), []byte("UNPRESERVED_FILES")) {
		t.Fatalf("ignored file did not block preview: %s", result.String())
	}
	if w := workspace("retire", "--id", dirty.ID, "--confirm"); w.State != "QUARANTINED" {
		t.Fatalf("retirement did not quarantine ignored file: %+v", w)
	}
	if w := workspace("retire", "--id", clean.ID, "--confirm"); w.State != "REMOVED" || w.Attempts != 1 {
		t.Fatalf("clean peer was not removed: %+v", w)
	}
	if _, err := os.Lstat(clean.Directory); !os.IsNotExist(err) {
		t.Fatalf("removed directory still present: %v", err)
	}
	if after, err := os.ReadFile(value); err != nil || string(after) != contents {
		t.Fatalf("ignored file was lost: %q, %v", after, err)
	}
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("foreign worktree was touched: %v", err)
	}
	if current := fixtureGitRun(t, git, repo, "rev-parse", "HEAD"); current != base {
		t.Fatalf("primary HEAD changed: %s", current)
	}
	list := run("list")
	if !bytes.Contains(list.Bytes(), []byte(dirty.ID)) || bytes.Contains(list.Bytes(), []byte(clean.ID)) {
		t.Fatalf("list lost outstanding obligations or included removed workspace: %s", list.String())
	}
	var ignored bytes.Buffer
	if err := runWorkspace("retire", []string{"--project-root", repo, "--git", git, "--confirm", "--id",
		"12345678-1234-1234-1234-123456789abc"}, &ignored); err == nil {
		t.Fatal("retired a workspace absent from the ownership ledger")
	}
	interrupted, err := db.ReserveWorktree(binding.Manifest.ProjectID, mission.MissionID, "", repo, parent, base, "interrupted")
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err = db.TransitionWorkspace(interrupted, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	g := committedArtifactGit{executable: git, root: repo}
	if _, err := g.workspaceGit(4096, "worktree", "add", "--detach", "--lock", "--reason", workspaceLock(interrupted),
		"--no-relative-paths", "--", interrupted.Directory, base); err != nil {
		t.Fatal(err)
	}
	recovered := workspace("reconcile", "--id", interrupted.ID)
	if recovered.State != "READY" || recovered.Version != interrupted.Version+1 {
		t.Fatalf("restart lost exact provisioning footprint: %+v", recovered)
	}
	pending, err := db.TransitionWorkspace(recovered, "CLEANUP_PENDING", recovered.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"unlock", "remove"} {
		if _, err := g.workspaceGit(4096, "worktree", operation, "--", pending.Directory); err != nil {
			t.Fatal(err)
		}
	}
	if w := workspace("reconcile", "--id", pending.ID); w.State != "REMOVED" {
		t.Fatalf("restart lost interrupted removal: %+v", w)
	}
	if listing := fixtureGitRun(t, git, repo, "worktree", "list", "--porcelain"); strings.Contains(listing, clean.ID) ||
		strings.Contains(listing, pending.ID) || !strings.Contains(listing, "foreign") || !strings.Contains(listing, dirty.ID) {
		t.Fatalf("unexpected registrations after recovery: %s", listing)
	}
}
