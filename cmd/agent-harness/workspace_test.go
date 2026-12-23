package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

type workspaceFixture struct {
	git, repo, base, parent string
	binding                 activation.CoordinatorBinding
	db                      *store.Store
	mission                 string
}

func newWorkspaceFixture(t *testing.T) workspaceFixture {
	t.Helper()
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
	t.Cleanup(func() { _ = db.Close() })
	mission, _, err := db.AdmitProjectTask(binding.Manifest.ProjectID, "Disposable workspace fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return workspaceFixture{git, repo, base, parent, binding, db, mission.MissionID}
}

func (f workspaceFixture) run(t *testing.T, op string, args ...string) bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	if err := runWorkspace(op, append([]string{"--project-root", f.repo, "--git", f.git}, args...), &output); err != nil {
		t.Fatal(err)
	}
	return output
}

func (f workspaceFixture) workspace(t *testing.T, op string, args ...string) store.Workspace {
	t.Helper()
	response := f.run(t, op, args...)
	var w store.Workspace
	if err := json.Unmarshal(response.Bytes(), &w); err != nil || w.ID == "" {
		t.Fatalf("invalid workspace response %q: %v", response.String(), err)
	}
	return w
}

func (f workspaceFixture) prepare(t *testing.T, request string) store.Workspace {
	t.Helper()
	w := f.workspace(t, "prepare", "--mission", f.mission, "--workspace-root", f.parent, "--base", f.base, "--request-id", request, "--confirm")
	if w.State != "READY" || w.AdminID != w.ID {
		t.Fatalf("unexpected provision: %+v", w)
	}
	return w
}

func TestArchivedUnhandedGitCleanRelease(t *testing.T) {
	f := newWorkspaceFixture(t)
	w := f.prepare(t, "unhanded")
	project, session, reservation, turn := f.binding.Manifest.ProjectID, core.NewID(), core.NewID(), core.NewID()
	_, task, err := f.db.AdmitCommittedArtifactTask(project, f.mission, "unhanded fixture", core.RoleImplementation, "fixture.go", strings.Repeat("a", 64), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.EnrollSessionForProjectRole(session, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueTaskDirective(task.ID, session, project, task.Version, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, turn); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RecoverStaleAssignment(project, task.ID, a.Generation, "fixture completed without handoff"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReconcileUnknownOutbox(project, outbox, "fixture-disposition", "fixture terminal observation"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	// Model verified native archive records; the file inventory and Git removal are real.
	fixture, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	execute := func(query string, args ...any) {
		t.Helper()
		if _, err := fixture.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	execute(`UPDATE outbox SET payload=json_set(payload,'$.receipt_kind','native_turn','$.queued_message_id',?) WHERE id=?`, turn, outbox)
	execute(`INSERT INTO native_worker_provisions(id,project_id,mission_id,grant_version,coordinator_session_id,request_id,role,state,native_session_id,created_at,finished_at)
		VALUES(?,?,?,1,'fixture-coordinator','fixture','implementation','OBSERVED',?,'fixture','fixture')`, reservation, project, f.mission, session)
	execute(`INSERT INTO workspace_native_writers(workspace_id,reservation_id,task_id,requested_version,task_version,assignment_id) VALUES(?,?,?,?,?,?)`, w.ID, reservation, task.ID, task.Version, task.Version, a.ID)
	execute(`INSERT INTO fresh_writer_contexts(reservation_id,generation,manifest,digest,outbox_id,started_turn_id) VALUES(?,?,'fixture','fixture',?,?)`, reservation, a.Generation, outbox, turn)
	execute(`INSERT INTO writable_worker_retirements(reservation_id,requested_at,finished_at,repair_outbox_id,repair_turn_id,runtime_socket,runtime_profile,repair_attempt_id)
		VALUES(?,'fixture','fixture',?,?,'fixture-socket','fixture-profile','fixture-attempt')`, reservation, outbox, turn)
	execute(`UPDATE sessions SET status='RETIRED' WHERE id=?`, session)
	args := []string{"--id", w.ID, "--archived-unhanded-outbox", outbox}
	if preview := f.run(t, "preview", args...); !bytes.Contains(preview.Bytes(), []byte("ELIGIBLE")) {
		t.Fatalf("clean archived worktree was not eligible: %s", preview.String())
	}
	dirty := filepath.Join(w.Directory, "retain.txt")
	if err := os.WriteFile(dirty, []byte("retain this file"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runWorkspace("retire", append([]string{"--project-root", f.repo, "--git", f.git, "--confirm"}, args...), &bytes.Buffer{}); err == nil {
		t.Fatal("protected release removed a changed worktree")
	}
	if b, err := os.ReadFile(dirty); err != nil || string(b) != "retain this file" {
		t.Fatalf("changed worktree was not preserved: %q %v", b, err)
	}
	if err := os.Remove(dirty); err != nil {
		t.Fatal(err)
	}
	// Lost finalization: actual removal occurs once, then absence-only reconcile.
	execute(`CREATE TRIGGER fixture_lost_unhanded_finalization BEFORE UPDATE OF state ON workspaces WHEN NEW.state='REMOVED' BEGIN SELECT RAISE(ABORT,'fixture'); END`)
	if err := runWorkspace("retire", append([]string{"--project-root", f.repo, "--git", f.git, "--confirm"}, args...), &bytes.Buffer{}); err == nil {
		t.Fatal("fixture failed to interrupt cleanup finalization")
	}
	if _, err := os.Lstat(w.Directory); !os.IsNotExist(err) {
		t.Fatalf("real clean worktree removal was not observed: %v", err)
	}
	execute(`DROP TRIGGER fixture_lost_unhanded_finalization`)
	removed := f.workspace(t, "reconcile", args...)
	if removed.State != "REMOVED" || removed.Attempts != 1 {
		t.Fatalf("cleanup did not reconcile exact attempt: %+v", removed)
	}
	if target, err := f.db.ManagedWriterRepairForArchive(project, outbox, turn, true); err != nil || !target.Archived || target.Workspace.ID != w.ID {
		t.Fatalf("archived original evidence lost: %+v %v", target, err)
	}
}

func TestWorkspaceGitLifecycle(t *testing.T) {
	f := newWorkspaceFixture(t)
	git, repo, base, parent, binding, db := f.git, f.repo, f.base, f.parent, f.binding, f.db
	const contents = "retain this ignored data"
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("valuable.cache\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(op string, args ...string) bytes.Buffer { t.Helper(); return f.run(t, op, args...) }
	workspace := func(op string, args ...string) store.Workspace { t.Helper(); return f.workspace(t, op, args...) }
	prepare := func(request string) store.Workspace { t.Helper(); return f.prepare(t, request) }
	dirty := prepare("dirty")
	clean := prepare("clean")
	hidden := prepare("hidden-change")
	metadata := prepare("extra-metadata")
	stream := prepare("alternate-data")
	gitlink := prepare("staged-gitlink")
	nested := filepath.Join(gitlink.Directory, "nested")
	fixtureGitRun(t, git, repo, "worktree", "add", "--detach", nested, base)
	fixtureGitRun(t, git, gitlink.Directory, "update-index", "--add", "--cacheinfo", "160000,"+base+",nested")
	if result := run("preview", "--id", gitlink.ID); !bytes.Contains(result.Bytes(), []byte("UNPRESERVED_FILES")) {
		t.Fatalf("staged gitlink did not block preview: %s", result.String())
	}
	if current := fixtureGitRun(t, git, nested, "rev-parse", "HEAD"); current != base {
		t.Fatalf("nested unrelated worktree was changed: %s", current)
	}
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
	interrupted, err := db.ReserveWorktree(binding.Manifest.ProjectID, f.mission, "", repo, parent, base, "interrupted")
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

func TestWorkspaceGitCleanEndurance(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_WORKSPACE_ENDURANCE") != "1" {
		t.Skip("100 real Git lifecycles require explicit opt-in")
	}
	f := newWorkspaceFixture(t)
	const count = 100
	unrelated := filepath.Join(f.parent, "unrelated")
	fixtureGitRun(t, f.git, f.repo, "worktree", "add", "--detach", unrelated, f.base)
	const preserved = "unrelated worktree evidence\n"
	preservedPath := filepath.Join(unrelated, "retain.txt")
	if err := os.WriteFile(preservedPath, []byte(preserved), 0600); err != nil {
		t.Fatal(err)
	}
	registryBefore := fixtureGitRun(t, f.git, f.repo, "worktree", "list", "--porcelain")
	refsBefore := fixtureGitRun(t, f.git, f.repo, "show-ref")
	started := time.Now()
	var prepareTotal, retireTotal time.Duration
	for n := 1; n <= count; n++ {
		start := time.Now()
		w := f.prepare(t, fmt.Sprintf("endurance-%03d", n))
		prepareTotal += time.Since(start)
		start = time.Now()
		finished := f.workspace(t, "retire", "--id", w.ID, "--confirm")
		retireTotal += time.Since(start)
		if finished.State != "REMOVED" || finished.Attempts != 1 {
			t.Fatalf("cycle %d failed: %+v", n, finished)
		}
	}
	if registryAfter := fixtureGitRun(t, f.git, f.repo, "worktree", "list", "--porcelain"); registryAfter != registryBefore {
		t.Fatalf("worktree registrations changed after endurance run: %s", registryAfter)
	}
	if refsAfter := fixtureGitRun(t, f.git, f.repo, "show-ref"); refsAfter != refsBefore {
		t.Fatalf("refs changed after endurance run: %s", refsAfter)
	}
	if entries, err := os.ReadDir(f.parent); err != nil || len(entries) != 1 || entries[0].Name() != "unrelated" {
		t.Fatalf("residual workspace directories: %v, %v", entries, err)
	}
	if entries, err := os.ReadDir(filepath.Join(f.repo, ".git", "worktrees")); err != nil || len(entries) != 1 || entries[0].Name() != "unrelated" {
		t.Fatalf("residual administrative directories: %v, %v", entries, err)
	}
	if after, err := os.ReadFile(preservedPath); err != nil || string(after) != preserved {
		t.Fatalf("unrelated file changed: %q, %v", after, err)
	}
	if items, truncated, err := f.db.Workspaces(f.binding.Manifest.ProjectID); err != nil || truncated || len(items) != 0 {
		t.Fatalf("outstanding workspace obligations: %+v, %t, %v", items, truncated, err)
	}
	t.Logf("%d pristine lifecycles in %s, mean prepare %s, mean retire %s, zero tracked residuals and unrelated checkout preserved",
		count, time.Since(started).Round(time.Millisecond), (prepareTotal / count).Round(time.Millisecond), (retireTotal / count).Round(time.Millisecond))
}
