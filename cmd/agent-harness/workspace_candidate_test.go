package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestWorkspaceCandidateSurvivesSourceRemovalAndReplays(t *testing.T) {
	f := newWorkspaceFixture(t)
	w := f.prepare(t, "candidate")
	const artifact = "candidate.txt"
	const content = "durable detached candidate"
	if err := os.WriteFile(filepath.Join(w.Directory, artifact), []byte(content+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, f.git, w.Directory, "add", "--", artifact)
	fixtureGitRun(t, f.git, w.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgSign=false", "commit", "--quiet", "-m", "candidate")
	revision := fixtureGitRun(t, f.git, w.Directory, "rev-parse", "HEAD")
	ref := "refs/agent-harness/candidates/" + w.ID
	preserve := func() store.WorkspaceCandidate {
		t.Helper()
		response := f.run(t, "preserve-candidate", "--id", w.ID, "--revision", revision, "--confirm")
		var candidate store.WorkspaceCandidate
		if err := json.Unmarshal(response.Bytes(), &candidate); err != nil || candidate.WorkspaceID != w.ID ||
			candidate.Revision != revision || candidate.Ref != ref || candidate.State != "PRESERVED" {
			t.Fatalf("candidate could not be confirmed: %s, %v", response.String(), err)
		}
		return candidate
	}
	dangling := "refs/heads/absent-candidate-fixture"
	fixtureGitRun(t, f.git, f.repo, "symbolic-ref", ref, dangling)
	if err := runWorkspace("preserve-candidate", []string{"--project-root", f.repo, "--git", f.git,
		"--id", w.ID, "--revision", revision, "--confirm"}, io.Discard); err == nil {
		t.Fatal("dangling symbolic ref was accepted")
	}
	if got := fixtureGitRun(t, f.git, f.repo, "symbolic-ref", ref); got != dangling {
		t.Fatal("dangling symbolic ref was changed")
	}
	fixtureGitRun(t, f.git, f.repo, "symbolic-ref", "--delete", ref)
	// A matching local ref alone cannot manufacture a Harness reservation.
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, revision)
	if err := runWorkspace("preserve-candidate", []string{"--project-root", f.repo, "--git", f.git,
		"--id", w.ID, "--revision", revision, "--confirm"}, io.Discard); err == nil {
		t.Fatal("preexisting unowned candidate ref was adopted")
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", "-d", ref, revision)
	// This first workspace uses the normal operator entry point to write and verify the ref.
	candidate := preserve()
	if replay := preserve(); replay != candidate {
		t.Fatalf("candidate response changed on repeat: %+v", replay)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD"); got != f.base {
		t.Fatal("candidate preservation moved primary HEAD")
	}
	if disposition := f.workspace(t, "retire", "--id", w.ID, "--confirm"); disposition.State != "QUARANTINED" {
		t.Fatalf("used workspace was improperly retired: %+v", disposition)
	}
	// Remove only this disposable checkout from outside Harness to exercise
	// preservation even if the original working directory becomes unavailable.
	fixtureGitRun(t, f.git, f.repo, "worktree", "unlock", "--", w.Directory)
	fixtureGitRun(t, f.git, f.repo, "worktree", "remove", "--", w.Directory)
	if err := os.Remove(f.parent); err != nil {
		t.Fatal(err)
	}
	if replay := preserve(); replay != candidate {
		t.Fatalf("source loss changed stored candidate: %+v", replay)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "show", ref+":"+artifact); got != content {
		t.Fatalf("preserved committed deliverable differs: %q", got)
	}
	t.Logf("detached candidate %s survives source removal under %s", revision, ref)
}

func TestWorkspaceCandidateReconcilesRecordedRefAfterLostReply(t *testing.T) {
	f := newWorkspaceFixture(t)
	w := f.prepare(t, "candidate-lost-reply")
	// The separate fixture commit has no working-tree effects. Its direct
	// reference models an effect completed before SQLite finalization.
	tree := fixtureGitRun(t, f.git, f.repo, "rev-parse", f.base+"^{tree}")
	revision := fixtureGitRun(t, f.git, f.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgSign=false", "commit-tree", tree, "-p", f.base, "-m", "fixture")
	reservation, err := f.db.ReserveWorkspaceCandidate(w, revision)
	if err != nil || reservation.State != "PENDING" {
		t.Fatalf("missing durable reservation: %+v, %v", reservation, err)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", reservation.Ref, revision)
	response := f.run(t, "preserve-candidate", "--id", w.ID, "--revision", revision, "--confirm")
	if !strings.Contains(response.String(), `"state":"PRESERVED"`) {
		t.Fatalf("lost ref response could not be reconciled: %s", response.String())
	}
}
