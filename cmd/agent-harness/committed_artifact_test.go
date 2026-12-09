package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestCommittedArtifactOperatorWorkflow(t *testing.T) {
	git, repo, revision := committedArtifactTestRepository(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if _, err := activation.Bootstrap(repo, "disposable"); err != nil {
		t.Fatal(err)
	}
	const artifactPath = "verified artifact.txt"
	const content = "committed result\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	if err := runCommittedArtifactAdmission([]string{"--project-root", repo, "--objective", "Verify a committed result",
		"--path", artifactPath, "--sha256", digest, "--confirm"}); err != nil {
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
	project := binding.Manifest.ProjectID
	ready, err := db.ReadyTasks(project, 2)
	if err != nil || len(ready) != 1 || ready[0].RequiredGate != store.CommittedArtifactGate {
		t.Fatalf("operator admission = %+v, %v", ready, err)
	}
	task := ready[0]
	_, dependent, err := db.AdmitTaskForMission(project, task.MissionID, "Consume the verified output", "TEST", core.RoleImplementation, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole("fixture-worker", project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, "fixture-worker", project, task.Version, "fixture-native-claim")
	if err != nil {
		t.Fatal(err)
	}
	const queueID = "fixture-queue-id"
	if err := db.SetOutboxSubmittedUnknown(outbox, queueID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AcknowledgeDirectiveDelivery(project, task.ID, assignment.ID, assignment.Generation, assignment.SessionID,
		outbox, queueID, "sha256:fixture-receipt", "fixture-ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckpointForSession(project, assignment, "{}"); err != nil {
		t.Fatal(err)
	}
	target, err := db.CommittedArtifactTarget(project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A changed working-tree file cannot satisfy or invalidate a predicate
	// about bytes in the specified immutable commit.
	if err := os.WriteFile(filepath.Join(repo, artifactPath), []byte("uncommitted change"), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--project-root", repo, "--task", task.ID, "--expected-version", fmt.Sprint(target.Version),
		"--revision", revision, "--git", git, "--confirm"}
	if err := runCommittedArtifactVerification(args); err != nil {
		t.Fatal(err)
	}
	if state, err := db.StatusForProject(task.ID, project); err != nil || state["state"] != core.Accepted {
		t.Fatalf("verified task state = %+v, %v", state, err)
	}
	if state, err := db.StatusForProject(dependent.ID, project); err != nil || state["state"] != core.Ready {
		t.Fatalf("dependent state = %+v, %v", state, err)
	}
	if err := runCommittedArtifactVerification(args); err == nil {
		t.Fatal("stale verification was applied twice")
	}
}

func TestCommittedArtifactGitRejectsRepositoryAndRevisionRedirection(t *testing.T) {
	git, repo, revision := committedArtifactTestRepository(t)
	reader := committedArtifactGit{executable: git, root: filepath.Join(repo, "child")}
	if err := os.Mkdir(reader.root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := reader.confirmHead(revision); err == nil {
		t.Fatal("artifact reader discovered a parent repository")
	}
	reader.root = repo
	if err := reader.confirmHead(strings.Repeat("0", len(revision))); err == nil {
		t.Fatal("artifact reader accepted a different revision")
	}
	if _, err := reader.observe(revision, "missing.txt"); err == nil {
		t.Fatal("artifact reader accepted an absent committed path")
	}
	fixtureGitRun(t, git, repo, "config", "include.path", "external-config")
	if err := reader.confirmHead(revision); err == nil {
		t.Fatal("artifact reader accepted repository configuration with an include")
	}
}

func TestCommittedArtifactGitRejectsLinkedObjectMetadata(t *testing.T) {
	git, repo, revision := committedArtifactTestRepository(t)
	pack := filepath.Join(repo, ".git", "objects", "pack")
	if err := os.Remove(pack); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "foreign-pack")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		shell := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
		command := exec.Command(shell, "/d", "/c", "mklink", "/j", pack, target)
		if output, err := command.CombinedOutput(); err != nil {
			t.Skipf("could not create a disposable Git metadata junction: %v (%s)", err, output)
		}
	} else if err := os.Symlink(target, pack); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(pack) })
	reader := committedArtifactGit{executable: git, root: repo}
	if err := reader.confirmHead(revision); err == nil {
		t.Fatal("artifact reader accepted a linked Git object storage directory")
	}
}

func committedArtifactTestRepository(t *testing.T) (git, repo, revision string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("requires a local Git executable")
	}
	git, err = filepath.EvalSymlinks(git)
	if err != nil {
		t.Fatal(err)
	}
	repo, err = filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, git, repo, "init", "--quiet")
	if err := os.WriteFile(filepath.Join(repo, "verified artifact.txt"), []byte("committed result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, git, repo, "add", "--", "verified artifact.txt")
	fixtureGitRun(t, git, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "--quiet", "-m", "fixture")
	return git, repo, fixtureGitRun(t, git, repo, "rev-parse", "HEAD")
}

func fixtureGitRun(t *testing.T, git, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command(git, append([]string{"-C", repo}, args...)...)
	for _, key := range []string{"SystemRoot", "WINDIR", "COMSPEC", "TEMP", "TMP"} {
		if value, ok := os.LookupEnv(key); ok {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ATTR_NOSYSTEM=1", "GIT_ALLOW_PROTOCOL=")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Git fixture %s: %v\n%s", args[0], err, output)
	}
	return strings.TrimSpace(string(output))
}
