package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestWorkspaceGitPreservedEndurance(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_WORKSPACE_PRESERVED_ENDURANCE") != "1" {
		t.Skip("100 preserved worktree lifecycles require explicit opt-in")
	}
	f := newWorkspaceFixture(t)
	project := f.binding.Manifest.ProjectID
	unrelated := filepath.Join(f.parent, "unrelated")
	fixtureGitRun(t, f.git, f.repo, "worktree", "add", "--detach", unrelated, f.base)
	peerFile := filepath.Join(unrelated, "untracked.txt")
	const peerText = "unrelated work remains untouched\n"
	if err := os.WriteFile(peerFile, []byte(peerText), 0600); err != nil {
		t.Fatal(err)
	}
	beforeWorktrees := fixtureGitRun(t, f.git, f.repo, "worktree", "list", "--porcelain")
	beforeBranches := fixtureGitRun(t, f.git, f.repo, "for-each-ref", "refs/heads", "refs/tags")
	primaryIndex, err := os.ReadFile(filepath.Join(f.repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	peerIndex, err := os.ReadFile(filepath.Join(f.repo, ".git", "worktrees", "unrelated", "index"))
	if err != nil {
		t.Fatal(err)
	}
	fixtures, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixtures.Close()
	const phases = 100
	type preserved struct {
		capture store.WorkspaceArtifactCapture
		text    string
	}
	items := make([]preserved, 0, phases)
	var prepare, preserve, retire time.Duration
	started := time.Now()
	for n := 1; n <= phases; n++ {
		request := fmt.Sprintf("preserved-endurance-%03d", n)
		path := request + ".txt"
		text := fmt.Sprintf("accepted workstream deliverable %03d\n", n)
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
		phase := time.Now()
		w := f.prepare(t, request)
		prepare += time.Since(phase)
		phase = time.Now()
		_, task, err := f.db.AdmitCommittedArtifactTask(project, f.mission, request, core.RoleImplementation, path, digest, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.EnrollSessionForProjectRole(request, project, core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
		assignment, outbox, _, err := f.db.ClaimAndQueueTaskDirective(task.ID, request, project, task.Version, request)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.SetOutboxSubmittedUnknown(outbox, request); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: project, Assignment: assignment, OutboxID: outbox, QueueID: request,
			Receipt: "sha256:fixture", Payload: request, Kind: store.CommittedArtifactGate, Outcome: "PASS", Digest: "sha256:" + digest}); err != nil {
			t.Fatal(err)
		}
		target, err := f.db.CommittedArtifactTarget(project, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Directory, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		var workerRevision string
		if n%2 == 0 {
			fixtureGitRun(t, f.git, w.Directory, "add", "--", path)
			fixtureGitRun(t, f.git, w.Directory, "-c", "user.name=Worker", "-c", "user.email=worker@example.invalid", "commit", "-m", request)
			workerRevision = fixtureGitRun(t, f.git, w.Directory, "rev-parse", "HEAD")
		}
		var output bytes.Buffer
		if err := runArtifactCandidate([]string{"--project-root", f.repo, "--git", f.git, "--task", task.ID,
			"--workspace", w.ID, "--base", f.base, "--expected-version", fmt.Sprint(target.Version), "--confirm"}, &output); err != nil {
			t.Fatal(err)
		}
		var capture store.WorkspaceArtifactCapture
		if err := json.Unmarshal(output.Bytes(), &capture); err != nil || capture.State != "PRESERVED" ||
			capture.WorkspaceID != w.ID || capture.AssignmentID != assignment.ID || capture.SHA256 != digest {
			t.Fatalf("cycle %d capture: %s, %v", n, output.Bytes(), err)
		}
		if workerRevision != "" && capture.Revision != workerRevision {
			t.Fatalf("cycle %d replaced the detached commit: %+v", n, capture)
		}
		git := committedArtifactGit{executable: f.git, root: f.repo}
		observation, err := git.verifyArtifactCandidate(target, f.base, capture.Revision)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.AcceptCommittedArtifact(target, observation, func() error {
			current, err := workspaceCandidateRef(git, capture.Ref)
			if err != nil || current != capture.Revision {
				return fmt.Errorf("preserved candidate changed: %w", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		// Model the previously observed native archive in SQLite. This test
		// performs real byte preservation, Git checks, and destruction, with no native session.
		tx, err := fixtures.Begin()
		if err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().UTC().Format(time.RFC3339Nano)
		if _, err = tx.Exec(`INSERT INTO native_worker_provisions(id,project_id,mission_id,grant_version,coordinator_session_id,request_id,role,state,native_session_id,created_at,finished_at)
			VALUES(?,?,?,1,'fixture-coordinator',?,'implementation','OBSERVED',?,?,?)`, request, project, f.mission, request, request, stamp, stamp); err == nil {
			_, err = tx.Exec(`INSERT INTO workspace_native_writers(workspace_id,reservation_id,task_id,requested_version,task_version,assignment_id)
				VALUES(?,?,?,?,?,?)`, w.ID, request, task.ID, task.Version, task.Version, assignment.ID)
		}
		if err == nil {
			_, err = tx.Exec(`INSERT INTO writable_worker_retirements(reservation_id,requested_at,finished_at) VALUES(?,?,?)`, request, stamp, stamp)
		}
		if err == nil {
			_, err = tx.Exec(`UPDATE sessions SET status='RETIRED' WHERE id=? AND project_id=?`, request, project)
		}
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		preserve += time.Since(phase)
		phase = time.Now()
		got := f.workspace(t, "retire", "--id", w.ID, "--confirm")
		retire += time.Since(phase)
		if got.State != "REMOVED" || got.Attempts != 1 {
			t.Fatalf("cycle %d retirement: %+v", n, got)
		}
		items = append(items, preserved{capture, text})
		if n%10 == 0 {
			t.Logf("%d preserved and retired worktrees in %s", n, time.Since(started).Round(time.Millisecond))
		}
	}
	if after := fixtureGitRun(t, f.git, f.repo, "worktree", "list", "--porcelain"); after != beforeWorktrees {
		t.Fatalf("worktree registry changed: %s", after)
	}
	if after := fixtureGitRun(t, f.git, f.repo, "for-each-ref", "refs/heads", "refs/tags"); after != beforeBranches {
		t.Fatalf("user refs changed: %s", after)
	}
	if entries, err := os.ReadDir(f.parent); err != nil || len(entries) != 1 || entries[0].Name() != "unrelated" {
		t.Fatalf("residual workspace paths: %v, %v", entries, err)
	}
	if entries, err := os.ReadDir(filepath.Join(f.repo, ".git", "worktrees")); err != nil || len(entries) != 1 || entries[0].Name() != "unrelated" {
		t.Fatalf("residual administrative directories: %v, %v", entries, err)
	}
	for p, before := range map[string][]byte{peerFile: []byte(peerText), filepath.Join(f.repo, ".git", "index"): primaryIndex,
		filepath.Join(f.repo, ".git", "worktrees", "unrelated", "index"): peerIndex} {
		if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, before) {
			t.Fatalf("protected fixture changed at %s: %v", p, err)
		}
	}
	if active, more, err := f.db.Workspaces(project); err != nil || more || len(active) != 0 {
		t.Fatalf("unresolved workspace obligations: %+v, %t, %v", active, more, err)
	}
	var retired, candidates int
	if err := fixtures.QueryRow(`SELECT count(*) FROM workspaces WHERE project_id=? AND state='REMOVED'`, project).Scan(&retired); err != nil || retired != phases {
		t.Fatalf("removed workspace audit count: %d, %v", retired, err)
	}
	if err := fixtures.QueryRow(`SELECT count(*) FROM workspace_candidates WHERE state='PRESERVED'`).Scan(&candidates); err != nil || candidates != phases {
		t.Fatalf("preserved candidate count: %d, %v", candidates, err)
	}
	git := committedArtifactGit{executable: f.git, root: f.repo}
	for _, item := range items {
		capture := item.capture
		if head, err := workspaceCandidateRef(git, capture.Ref); err != nil || head != capture.Revision {
			t.Fatalf("lost candidate %s: %v", capture.Ref, err)
		}
		if raw, err := git.workspaceGit(4096, "show", capture.Ref+":"+capture.Path); err != nil || string(raw) != item.text {
			t.Fatalf("lost or changed bytes for %s: %v", capture.Ref, err)
		}
	}
	t.Logf("%d preserved lifecycles in %s, mean prepare %s, evidence and preservation %s, retire %s; no unexplained paths or lost deliverables",
		phases, time.Since(started).Round(time.Millisecond), (prepare / phases).Round(time.Millisecond), (preserve / phases).Round(time.Millisecond), (retire / phases).Round(time.Millisecond))
}
