package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestWorkspaceArtifactCaptureUsesPinnedWorktreeAndPreservesHandoff(t *testing.T) {
	t.Run("working file", func(t *testing.T) { testWorkspaceArtifactCapture(t, false) })
	t.Run("native commit", func(t *testing.T) { testWorkspaceArtifactCapture(t, true) })
}

func testWorkspaceArtifactCapture(t *testing.T, nativeCommit bool) {
	f := newWorkspaceFixture(t)
	w := f.prepare(t, "worker-fixture")
	peer := f.prepare(t, "peer-fixture")
	const path = "verified artifact.txt"
	const content = "workspace worker result\r\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	project := f.binding.Manifest.ProjectID
	_, task, err := f.db.AdmitCommittedArtifactTask(project, f.mission, "verify workspace result", core.RoleImplementation, path, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, dependent, err := f.db.AdmitTaskForMission(project, f.mission, "consume verified result", "TEST", core.RoleImplementation, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	const worker = "fixture-worker"
	if err := f.db.EnrollSessionForProjectRole(worker, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version, "claim")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "fixture-queue"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: project, Assignment: a,
		OutboxID: outbox, QueueID: "fixture-queue", Receipt: "sha256:fixture", Payload: "fixture output",
		Kind: "TEST", Outcome: "PASS", Digest: "sha256:" + digest}); err != nil {
		t.Fatal(err)
	}
	target, err := f.db.CommittedArtifactTarget(project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	arguments := func(workspace string, version int) []string {
		return []string{"--project-root", f.repo, "--git", f.git, "--task", task.ID, "--workspace", workspace,
			"--base", f.base, "--expected-version", fmt.Sprint(version), "--confirm"}
	}
	if err := runArtifactCandidate(arguments(w.ID, target.Version), io.Discard); err == nil {
		t.Fatal("capture accepted bytes that did not match the pinned digest")
	}
	if err := os.WriteFile(filepath.Join(w.Directory, path), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runArtifactCandidate(arguments(w.ID, target.Version+1), io.Discard); err == nil {
		t.Fatal("capture accepted a stale handoff version")
	}
	expectedHead := f.base
	if nativeCommit {
		fixtureGitRun(t, f.git, w.Directory, "add", "--", path)
		fixtureGitRun(t, f.git, w.Directory, "update-index", "--chmod=+x", "--", path)
		tree := fixtureGitRun(t, f.git, w.Directory, "write-tree")
		unsafeMode := fixtureGitRun(t, f.git, w.Directory, "-c", "user.name=Worker", "-c", "user.email=worker@example.invalid", "commit-tree", tree, "-p", f.base, "-m", "executable artifact")
		git := committedArtifactGit{executable: f.git, root: f.repo}
		if _, err := git.verifyArtifactCandidate(target, f.base, unsafeMode); err == nil {
			t.Fatal("verification accepted a new artifact with an executable mode")
		}
		fixtureGitRun(t, f.git, w.Directory, "update-index", "--chmod=-x", "--", path)
		fixtureGitRun(t, f.git, w.Directory, "-c", "user.name=Worker", "-c", "user.email=worker@example.invalid", "commit", "-m", "worker deliverable")
		expectedHead = fixtureGitRun(t, f.git, w.Directory, "rev-parse", "HEAD")
	}
	indexPaths := []string{filepath.Join(f.repo, ".git", "index"), filepath.Join(f.repo, ".git", "worktrees", w.AdminID, "index")}
	before := make([][]byte, len(indexPaths))
	for i, index := range indexPaths {
		before[i], err = os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}
	}
	injector, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	if _, err := injector.Exec(`CREATE TRIGGER fixture_fail_capture_confirmation BEFORE UPDATE OF state ON workspace_candidates
		WHEN NEW.state='PRESERVED' BEGIN SELECT RAISE(ABORT,'fixture lost finalization'); END`); err != nil {
		t.Fatal(err)
	}
	if err := runArtifactCandidate(arguments(w.ID, target.Version), io.Discard); err == nil {
		t.Fatal("capture did not report failed SQLite confirmation")
	}
	pending, exists, err := f.db.WorkspaceArtifactCapture(w)
	if err != nil || !exists || pending.State != "PENDING" ||
		fixtureGitRun(t, f.git, f.repo, "rev-parse", pending.Ref) != pending.Revision {
		t.Fatalf("interrupted capture did not retain exact reservation and ref: %+v, %v", pending, err)
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_fail_capture_confirmation`); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runArtifactCandidate(arguments(w.ID, target.Version), &output); err != nil {
		t.Fatal(err)
	}
	var capture store.WorkspaceArtifactCapture
	if err := json.Unmarshal(output.Bytes(), &capture); err != nil || capture.State != "PRESERVED" ||
		capture.AssignmentID != a.ID || capture.Generation != a.Generation || capture.SHA256 != digest {
		t.Fatalf("unexpected capture: %s, %v", output.String(), err)
	}
	if nativeCommit {
		if capture.Revision != expectedHead {
			t.Fatalf("capture replaced the native commit: %+v", capture)
		}
		git := committedArtifactGit{executable: f.git, root: f.repo}
		if got, err := inspectWorkspaceCleanup(git, w); err != nil || got != "REGISTRATION_MISSING_OR_CHANGED" {
			t.Fatalf("uncaptured detached HEAD was eligible for cleanup: %s, %v", got, err)
		}
		if got, err := inspectPreservedWorkspaceCleanup(git, w, capture); err != nil || got != "ELIGIBLE" {
			t.Fatalf("preserved native commit was ineligible for cleanup: %s, %v", got, err)
		}
		if err := os.WriteFile(filepath.Join(w.Directory, "extra.txt"), []byte("unpreserved"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := inspectPreservedWorkspaceCleanup(git, w, capture); err != nil || got == "ELIGIBLE" {
			t.Fatalf("unpreserved file was eligible for cleanup: %s, %v", got, err)
		}
	}
	for i, index := range indexPaths {
		if after, err := os.ReadFile(index); err != nil || !bytes.Equal(after, before[i]) {
			t.Fatalf("capture changed a checkout index: %v", err)
		}
	}
	for checkout, expected := range map[string]string{f.repo: f.base, w.Directory: expectedHead, peer.Directory: f.base} {
		if head := fixtureGitRun(t, f.git, checkout, "rev-parse", "HEAD"); head != expected {
			t.Fatalf("capture moved checkout HEAD at %q", checkout)
		}
	}
	if err := os.WriteFile(filepath.Join(peer.Directory, path), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runArtifactCandidate(arguments(peer.ID, target.Version), io.Discard); err == nil {
		t.Fatal("same handoff was captured from a second workspace")
	}
	if state, err := f.db.StatusForProject(dependent.ID, project); err != nil || state["state"] != core.Pending {
		t.Fatalf("capture released the dependent: %+v, %v", state, err)
	}
	if got := f.workspace(t, "retire", "--id", w.ID, "--confirm"); got.State != "QUARANTINED" {
		t.Fatalf("capture allowed used-work retirement: %+v", got)
	}
	// Replay reads the preserved revision even after later working-file drift.
	if err := os.WriteFile(filepath.Join(w.Directory, path), []byte("later unpreserved change"), 0600); err != nil {
		t.Fatal(err)
	}
	var replay bytes.Buffer
	if err := runArtifactCandidate(arguments(w.ID, target.Version), &replay); err != nil || replay.String() != output.String() {
		t.Fatalf("capture replay changed: %s, %v", replay.String(), err)
	}
	// Simulate acceptance winning before capture confirmation. The exact
	// ref already exists, so readback can still finalize its reservation.
	if _, err := injector.Exec(`UPDATE workspace_candidates SET state='PENDING' WHERE workspace_id=?`, w.ID); err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", "HEAD", capture.Revision, f.base)
	if err := runCommittedArtifactVerification([]string{"--project-root", f.repo, "--git", f.git, "--task", task.ID,
		"--expected-version", fmt.Sprint(target.Version), "--revision", capture.Revision, "--confirm"}); err != nil {
		t.Fatal(err)
	}
	replay.Reset()
	if err := runArtifactCandidate(arguments(w.ID, target.Version), &replay); err != nil || replay.String() != output.String() {
		t.Fatalf("accepted handoff did not replay the preserved result: %s, %v", replay.String(), err)
	}
	replay.Reset()
	if err := runArtifactCandidate(arguments(w.ID, target.Version), &replay); err != nil || replay.String() != output.String() {
		t.Fatalf("accepted handoff changed its finalized readback: %s, %v", replay.String(), err)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", "-d", capture.Ref, capture.Revision)
	if err := runArtifactCandidate(arguments(w.ID, target.Version), io.Discard); err == nil {
		t.Fatal("an accepted handoff recreated a missing capture ref")
	}
	if state, err := f.db.StatusForProject(dependent.ID, project); err != nil || state["state"] != core.Ready {
		t.Fatalf("verified integration did not release the dependent: %+v, %v", state, err)
	}
	t.Log(output.String())
}
