package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/mcp"
	"agent-harness/internal/store"
)

func TestCommittedArtifactOperatorWorkflow(t *testing.T) {
	testCommittedArtifactOperatorWorkflow(t, false)
}

func TestArtifactCandidateOperatorWorkflow(t *testing.T) {
	testCommittedArtifactOperatorWorkflow(t, true)
}

func testCommittedArtifactOperatorWorkflow(t *testing.T, prepare bool) {
	git, repo, revision := committedArtifactTestRepository(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	if _, err := activation.Bootstrap(repo, "disposable"); err != nil {
		t.Fatal(err)
	}
	const artifactPath = "verified artifact.txt"
	content := "committed result\n"
	if prepare {
		content = "writer result\r\n"
	}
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
	if prepare {
		base := revision
		if err := os.WriteFile(filepath.Join(repo, "unrelated.txt"), []byte("staged unrelated file\n"), 0600); err != nil {
			t.Fatal(err)
		}
		fixtureGitRun(t, git, repo, "add", "--", "unrelated.txt")
		staged := fixtureGitRun(t, git, repo, "diff", "--cached", "--name-only")
		refs := fixtureGitRun(t, git, repo, "show-ref")
		indexPath := filepath.Join(repo, ".git", "index")
		index, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("*.txt text eol=lf\n"), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"--project-root", repo, "--task", task.ID, "--expected-version", fmt.Sprint(target.Version),
			"--base", base, "--git", git}
		if err := runArtifactCandidate(args, io.Discard); err == nil {
			t.Fatal("prepared without explicit operator confirmation")
		}
		args = append(args, "--confirm")
		stale := append(append([]string(nil), args...), "--expected-version", fmt.Sprint(target.Version+1))
		if err := runArtifactCandidate(stale, io.Discard); err == nil || !strings.Contains(err.Error(), "handoff version changed") {
			t.Fatalf("prepared under stale handoff version: %v", err)
		}
		if err := runArtifactCandidate(args, io.Discard); err == nil || !strings.Contains(err.Error(), "working artifact does not match") {
			t.Fatalf("prepared incorrect artifact: %v", err)
		}
		if err := os.WriteFile(filepath.Join(repo, artifactPath), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		if err := runArtifactCandidate(args, &output); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Candidate string `json:"candidate"`
			State     string `json:"state"`
			SHA256    string `json:"sha256"`
		}
		if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.State != "CANDIDATE_PREPARED" || result.SHA256 != digest {
			t.Fatalf("unexpected preparation result: %s, %v", output.String(), err)
		}
		t.Log(output.String())
		revision = result.Candidate
		if got := fixtureGitRun(t, git, repo, "rev-parse", revision+"^"); got != base {
			t.Fatalf("candidate has parent %q, want %q", got, base)
		}
		if got := fixtureGitRun(t, git, repo, "diff-tree", "--no-commit-id", "--name-only", "-r", revision); got != artifactPath {
			t.Fatalf("candidate includes unexpected paths: %q", got)
		}
		if got := fixtureGitRun(t, git, repo, "show-ref"); got != refs {
			t.Fatalf("candidate changed refs: %q", got)
		}
		if got := fixtureGitRun(t, git, repo, "diff", "--cached", "--name-only"); got != staged {
			t.Fatalf("candidate changed staged files: %q", got)
		}
		if after, err := os.ReadFile(indexPath); err != nil || !bytes.Equal(after, index) {
			t.Fatalf("candidate changed normal index bytes: %v", err)
		}
		if err := runCommittedArtifactVerification([]string{"--project-root", repo, "--task", task.ID, "--expected-version", fmt.Sprint(target.Version),
			"--revision", revision, "--git", git, "--confirm"}); err == nil {
			t.Fatal("candidate accepted before integration")
		}
		if state, err := db.StatusForProject(dependent.ID, project); err != nil || state["state"] != core.Pending {
			t.Fatalf("candidate released dependent before acceptance: %+v, %v", state, err)
		}
		// Represent an explicit local operator decision in this disposable repository.
		fixtureGitRun(t, git, repo, "update-ref", "HEAD", revision, base)
		if err := runArtifactCandidate(args, io.Discard); err == nil {
			t.Fatal("candidate accepted stale base after integration")
		}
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

func TestArtifactCandidateRejectsNonportableCheckoutPaths(t *testing.T) {
	_, repo, _ := committedArtifactTestRepository(t)
	for _, path := range []string{"../outside", ".GIT/HEAD", "verified artifact.txt.", "verified artifact.txt:alternate"} {
		if _, err := readArtifactCandidate(repo, path); err == nil {
			t.Errorf("read disallowed path %q", path)
		}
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

func TestCoordinatorVerifiesCommittedArtifactThroughMCP(t *testing.T) {
	git, repo, revision := committedArtifactTestRepository(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	bootstrap, err := activation.Bootstrap(repo, "disposable")
	if err != nil {
		t.Fatal(err)
	}
	const coordinator, worker = "fixture-coordinator", "fixture-reviewer"
	enrollment, err := activation.SelfEnroll(bootstrap.Manifest, coordinator, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(bootstrap.Manifest, enrollment.Code); err != nil {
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
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("committed result\n")))
	mission, task, err := db.AdmitCommittedArtifactTask(project, "", "Verify the committed result", core.RoleReviewer,
		"verified artifact.txt", digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, next, err := db.AdmitTaskForMission(project, mission.MissionID, "Consume the verified output", "TEST", core.RoleImplementation, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole(worker, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version, "fixture-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "fixture-queue"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AcknowledgeDirectiveDelivery(project, task.ID, a.ID, a.Generation, worker, outbox, "fixture-queue", "sha256:fixture", "fixture-ack"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckpointForSession(project, a, "{}"); err != nil {
		t.Fatal(err)
	}
	target, err := db.CommittedArtifactTarget(project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	foreignMission := core.Mission{ProjectID: project, MissionID: "fixture-second-mission", Objective: "Separate lane of authority", Authority: "fixture", PolicyVersion: 1}
	if err := db.Admit(foreignMission, core.Task{ID: "fixture-other-task", MissionID: foreignMission.MissionID, Objective: "Prepare foreign mission", RequiredGate: "TEST", Version: 1}); err != nil {
		t.Fatal(err)
	}
	_, foreignTask, err := db.AdmitCommittedArtifactTask(project, foreignMission.MissionID, "Foreign artifact handoff", core.RoleReviewer,
		"verified artifact.txt", digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole("fixture-other-reviewer", project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	foreignAssignment, _, _, err := db.ClaimAndQueueTaskDirective(foreignTask.ID, "fixture-other-reviewer", project, foreignTask.Version, "fixture-other-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckpointForSession(project, foreignAssignment, "{}"); err != nil {
		t.Fatal(err)
	}
	planning, err := db.IssueCoordinatorGrant(project, mission.MissionID, coordinator, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	open := func(version int) *mcp.Server {
		t.Helper()
		workspace, err := binding.PrepareWorkspace(version)
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(workspace)
		server, err := openCoordinatorMCP(repo, version)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Store.Close() })
		return server
	}
	planningServer := open(planning.Version)
	readContext := func(server *mcp.Server) string {
		return coordinatorArtifactMCP(t, server, "tools/call", map[string]any{"name": "coordinator_context", "arguments": map[string]any{}})
	}
	if output := readContext(planningServer); strings.Contains(output, "artifact_handoffs") || strings.Contains(output, task.ID) {
		t.Fatalf("planning-only connection received delegated artifact handoffs: %s", output)
	}
	const tool = "coordinator_verify_artifact"
	args := map[string]any{"task_id": task.ID, "expected_version": target.Version, "revision": revision}
	if output := coordinatorArtifactMCP(t, planningServer, "tools/list", nil); strings.Contains(output, tool) {
		t.Fatal("planning-only grant advertised artifact verification")
	}
	request := map[string]any{"name": tool, "arguments": args}
	if output := coordinatorArtifactMCP(t, planningServer, "tools/call", request); !strings.Contains(output, `"error":`) {
		t.Fatalf("planning-only grant verification did not fail: %s", output)
	}
	grant, err := db.IssueCoordinatorArtifactGrant(project, mission.MissionID, coordinator, planning.Version, 2, "", "", git, false)
	if err != nil {
		t.Fatal(err)
	}
	server := open(grant.Version)
	if output := readContext(server); !strings.Contains(output, `\"artifact_handoffs_status\":\"PENDING\"`) ||
		!strings.Contains(output, fmt.Sprintf(`\"task_id\":\"%s\",\"expected_version\":%d`, task.ID, target.Version)) || strings.Contains(output, foreignTask.ID) {
		t.Fatalf("artifact handoff context was missing or exceeded its mission grant: %s", output)
	}
	if output := coordinatorArtifactMCP(t, server, "tools/list", nil); !strings.Contains(output, tool) {
		t.Fatal("explicit artifact grant omitted its tool")
	}
	args["git"] = git
	if output := coordinatorArtifactMCP(t, server, "tools/call", request); !strings.Contains(output, `"error":`) {
		t.Fatalf("untrusted executable input was accepted: %s", output)
	}
	delete(args, "git")
	if output := coordinatorArtifactMCP(t, server, "tools/call", request); strings.Contains(output, `"error":`) || !strings.Contains(output, "ACCEPTED") {
		t.Fatalf("coordinator artifact verification did not accept: %s", output)
	}
	if state, err := db.StatusForProject(next.ID, project); err != nil || state["state"] != core.Ready {
		t.Fatalf("dependent state = %+v, %v", state, err)
	}
	output := readContext(server)
	var response struct {
		Result struct {
			Content []struct{ Text string }
		}
	}
	var progress struct {
		HandoffStatus string                `json:"artifact_handoffs_status"`
		Handoffs      []json.RawMessage     `json:"artifact_handoffs"`
		Mission       store.MissionProgress `json:"mission_progress"`
	}
	if err := json.Unmarshal([]byte(output), &response); err != nil || len(response.Result.Content) != 1 {
		t.Fatalf("invalid coordinator context response: %s, %v", output, err)
	}
	if err := json.Unmarshal([]byte(response.Result.Content[0].Text), &progress); err != nil ||
		progress.HandoffStatus != "NONE" || len(progress.Handoffs) != 0 || strings.Contains(output, foreignTask.ID) {
		t.Fatalf("pending handoffs included accepted or foreign work: %+v, %v", progress, err)
	}
	accepted := progress.Mission.AcceptedTasks.Items
	if len(accepted) != 1 || accepted[0].ID != task.ID || accepted[0].Acceptance.Status != "RECORDED" || accepted[0].Acceptance.Revision != revision {
		t.Fatalf("mission progress omitted the exact accepted revision: %+v", accepted)
	}
	if _, err := db.RevokeCoordinatorGrant(project, grant.Version); err != nil {
		t.Fatal(err)
	}
	if output := readContext(server); strings.Contains(output, "artifact_handoffs") {
		t.Fatalf("revoked connection retained delegated artifact handoff context: %s", output)
	}
	if output := coordinatorArtifactMCP(t, server, "tools/call", request); !strings.Contains(output, `"error":`) {
		t.Fatalf("revoked coordinator retained verification: %s", output)
	}
}

func coordinatorArtifactMCP(t *testing.T, s *mcp.Server, method string, params any) string {
	t.Helper()
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := s.Serve(bytes.NewReader(append(request, '\n')), &output); err != nil {
		t.Fatal(err)
	}
	return output.String()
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

func TestStableCoordinatorFollowsApprovedGrantWithoutRelinking(t *testing.T) {
	git, repo, revision := committedArtifactTestRepository(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	bootstrap, err := activation.Bootstrap(repo, "disposable")
	if err != nil {
		t.Fatal(err)
	}
	approve := func(m activation.Manifest, session string) activation.Manifest {
		t.Helper()
		pending, err := activation.SelfEnroll(m, session, core.RoleCoordinator)
		if err != nil {
			t.Fatal(err)
		}
		approved, _, err := activation.Approve(m, pending.Code)
		if err != nil {
			t.Fatal(err)
		}
		return approved
	}
	const session = "fixture-coordinator"
	manifest := approve(bootstrap.Manifest, session)
	binding, err := activation.BindCoordinator(repo)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mission, task, err := db.AdmitProjectTask(manifest.ProjectID, "Recover connected work", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	enable := func(version int, options ...string) store.CoordinatorGrant {
		t.Helper()
		original := os.Args
		defer func() { os.Args = original }()
		os.Args = append([]string{"agent-harness", "coordinator", "enable", "--project-root", repo, "--mission", mission.MissionID, "--expected-version", fmt.Sprint(version), "--max-concurrency", "1", "--confirm"}, options...)
		if err := runCoordinator(); err != nil {
			t.Fatal(err)
		}
		grant, err := db.CoordinatorGrant(manifest.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return grant
	}
	initial := enable(0, "--stable-workspace")
	workspace := binding.Workspace(initial.Version)
	t.Chdir(workspace)
	first, err := openFollowingCoordinatorMCP(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Store.Close()
	startupCatalog := coordinatorArtifactMCP(t, first, "tools/list", nil)
	for _, name := range []string{
		"coordinator_initialize", "coordinator_amend_objective", "coordinator_task_admit", "coordinator_agent_publish",
		"coordinator_workspace_prepare", "coordinator_launch_fresh_writer", "coordinator_workspace_capture_artifact",
		"coordinator_prepare_capture_snapshot", "coordinator_launch_fresh_reviewer", "coordinator_native_assignments",
		"coordinator_recover_fresh_execution", "coordinator_settle_capture_review", "coordinator_review_artifact",
		"coordinator_worker_status", "coordinator_interrupt_writer", "coordinator_interrupt_reviewer", "coordinator_approval_inbox",
		"coordinator_integration_prepare", "coordinator_integration_check", "coordinator_integration_accept",
		"coordinator_capture_directory_deliverable", "coordinator_read_directory_deliverable",
		"coordinator_retire_completed_managed_writer", "coordinator_retire_reviewer",
		"coordinator_workspace_cleanup", "coordinator_mission_complete",
	} {
		if !strings.Contains(startupCatalog, `"name":"`+name+`"`) {
			t.Errorf("startup catalog missing %s", name)
		}
	}
	callStamped := func(name string, version int, args map[string]any) string {
		t.Helper()
		args["grant_version"] = version
		return coordinatorArtifactMCP(t, first, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	prepare := func(version int) string {
		return callStamped("coordinator_workspace_prepare", version, map[string]any{"request_id": "not-delegated"})
	}
	if out := prepare(initial.Version); !strings.Contains(out, "worktree preparation is unavailable") {
		t.Fatalf("cached worktree tool gained authority: %s", out)
	}
	objective, err := db.CoordinatorObjectiveHistory(initial)
	if err != nil {
		t.Fatal(err)
	}
	amend := func(version int) string {
		return callStamped("coordinator_amend_objective", version, map[string]any{"request_id": "cached-amendment", "expected_version": objective.MissionVersion, "objective": "Amended fixture objective"})
	}
	if out := amend(initial.Version); !strings.Contains(out, "does not authorize objective amendment") {
		t.Fatalf("cached objective amendment gained initial authority: %s", out)
	}
	if out := callStamped("coordinator_approval_inbox", initial.Version, map[string]any{}); !strings.Contains(out, "approval inbox requires") {
		t.Fatalf("cached approval inbox gained runtime authority: %s", out)
	}
	for _, tool := range []string{"coordinator_interrupt_writer", "coordinator_interrupt_reviewer"} {
		out := callStamped(tool, initial.Version, map[string]any{"reservation_id": "unbound", "turn_id": "unbound", "request_id": "not-delegated"})
		if !strings.Contains(out, "worker interruption is unavailable") {
			t.Fatalf("cached interruption tool gained authority: %s", out)
		}
	}
	if out := callStamped("coordinator_worker_status", initial.Version, map[string]any{"reservation_id": "unbound"}); !strings.Contains(out, "native worker operation is unavailable") {
		t.Fatalf("cached worker status tool gained authority: %s", out)
	}
	readDocument := func(version int, workspace string) string {
		return callStamped("coordinator_read_directory_deliverable", version, map[string]any{"workspace_id": workspace})
	}
	captureDocument := func(version int, workspace string, workspaceVersion int) string {
		return callStamped("coordinator_capture_directory_deliverable", version, map[string]any{
			"workspace_id": workspace, "expected_version": workspaceVersion, "sha256": strings.Repeat("a", 64),
		})
	}
	if out := readDocument(initial.Version, "no-document"); !strings.Contains(out, "deliverable read requires an artifact workspace grant") {
		t.Fatalf("cached document tool gained authority: %s", out)
	}
	if out := captureDocument(initial.Version, "no-document", 1); !strings.Contains(out, "directory capture requires a delegated workspace") {
		t.Fatalf("cached capture tool gained authority: %s", out)
	}
	call := func(name string) string {
		out := coordinatorArtifactMCP(t, first, "tools/call", map[string]any{"name": name, "arguments": map[string]any{}})
		var reply struct {
			Result struct{ Content []struct{ Text string } }
		}
		if err := json.NewDecoder(strings.NewReader(out)).Decode(&reply); err == nil && len(reply.Result.Content) == 1 {
			return reply.Result.Content[0].Text
		}
		return out
	}
	if out := call("coordinator_context"); !strings.Contains(out, `"available":true`) {
		t.Fatalf("initial coordinator context: %s", out)
	}
	next := enable(initial.Version, "--artifact-git", git, "--allow-objective-amendment")
	if binding.Workspace(next.Version) != workspace {
		t.Fatal("replacement changed the stable workspace")
	}
	if _, err := os.Stat(filepath.Join(binding.Manifest.StateRoot, fmt.Sprintf("coordinator-%d", next.Version))); !os.IsNotExist(err) {
		t.Fatalf("replacement required a versioned directory: %v", err)
	}
	if out := call("coordinator_verify_artifact"); !strings.Contains(out, "read coordinator_context before continuing") {
		t.Fatalf("request crossed an unacknowledged grant replacement: %s", out)
	}
	invalid := coordinatorArtifactMCP(t, first, "tools/call", map[string]any{"name": "coordinator_context", "arguments": map[string]any{"unexpected": true}})
	if strings.Contains(invalid, "notifications/tools/list_changed") {
		t.Fatalf("invalid context adopted the replacement: %s", invalid)
	}
	if out := call("coordinator_verify_artifact"); !strings.Contains(out, "read coordinator_context before continuing") {
		t.Fatalf("invalid context cleared the rebind fence: %s", out)
	}
	raw := coordinatorArtifactMCP(t, first, "tools/call", map[string]any{"name": "coordinator_context", "arguments": map[string]any{}})
	if !strings.Contains(raw, `"method":"notifications/tools/list_changed"`) {
		t.Fatalf("grant change did not notify the connected client: %s", raw)
	}
	if out := call("coordinator_context"); !strings.Contains(out, `"available":true`) || !strings.Contains(out, fmt.Sprintf(`"grant_version":%d`, next.Version)) {
		t.Fatalf("stable coordinator did not rebind: %s", out)
	}
	if out := amend(initial.Version); !strings.Contains(out, "grant version is required") {
		t.Fatalf("cached objective amendment accepted displaced grant: %s", out)
	}
	if out := amend(next.Version); strings.Contains(out, `"error":`) || !strings.Contains(out, "Amended fixture objective") {
		t.Fatalf("cached objective amendment failed under explicit current delegation: %s", out)
	}
	if out := coordinatorArtifactMCP(t, first, "tools/list", nil); !strings.Contains(out, "coordinator_verify_artifact") {
		t.Fatalf("grant-specific tools did not refresh: %s", out)
	}
	setPriority := func(s *mcp.Server, version int) string {
		return coordinatorArtifactMCP(t, s, "tools/call", map[string]any{"name": "coordinator_task_set_priority", "arguments": map[string]any{"grant_version": version, "task_id": task.ID, "expected_version": task.Version, "priority": 9}})
	}
	stale := setPriority(first, initial.Version)
	if !strings.Contains(stale, "grant version is required") {
		t.Fatalf("old request ran under replacement grant: %s", stale)
	}
	current := setPriority(first, next.Version)
	if strings.Contains(current, `"error":`) {
		t.Fatalf("current grant request failed: %s", current)
	}
	reopenedServer, err := openFollowingCoordinatorMCP(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer reopenedServer.Store.Close()
	staleAfterRestart := setPriority(reopenedServer, initial.Version)
	if !strings.Contains(staleAfterRestart, "grant version is required") {
		t.Fatalf("reconnect accepted an old stamped request: %s", staleAfterRestart)
	}
	revoked, err := db.RevokeCoordinatorGrant(manifest.ProjectID, next.Version)
	if err != nil {
		t.Fatal(err)
	}
	if out := call("coordinator_context"); strings.Contains(out, `"available":true`) {
		t.Fatalf("revoked grant remained active: %s", out)
	}
	reopened, err := db.IssueCoordinatorGrant(manifest.ProjectID, mission.MissionID, session, revoked.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if out := call("coordinator_context"); !strings.Contains(out, fmt.Sprintf(`"grant_version":%d`, reopened.Version)) {
		t.Fatalf("stable coordinator did not recover an approved grant: %s", out)
	}
	initialization := enable(reopened.Version, "--mission", "")
	initialize := func(version int) string {
		return callStamped("coordinator_initialize", version, map[string]any{
			"request_id": "cached-initialize", "objective": "Initialize from the cached Desktop catalog",
		})
	}
	if out := initialize(initialization.Version); !strings.Contains(out, "read coordinator_context before continuing") {
		t.Fatalf("cached initialization bypassed grant adoption: %s", out)
	}
	if out := call("coordinator_context"); !strings.Contains(out, `"initialization_pending":true`) {
		t.Fatalf("initialization grant unavailable: %s", out)
	}
	if out := initialize(reopened.Version); !strings.Contains(out, "grant version is required") {
		t.Fatalf("cached initialization accepted stale authority: %s", out)
	}
	if out := initialize(initialization.Version); strings.Contains(out, `"error":`) || !strings.Contains(out, "Initialize from the cached Desktop catalog") {
		t.Fatalf("cached initialization could not use the current grant without listing tools again: %s", out)
	}
	if out := prepare(initialization.Version); !strings.Contains(out, "worktree preparation is unavailable") {
		t.Fatalf("initialization grant gained workspace authority: %s", out)
	}
	activeGrant := initialization
	if runtime.GOOS == "windows" {
		pool, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		socketDir, err := os.MkdirTemp("", "ahc-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.Remove(socketDir)
		socket := filepath.Join(socketDir, "a.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		delivery, err := db.IssueCoordinatorWritableWorkerGrant(store.CoordinatorGrant{
			ProjectID: manifest.ProjectID, MissionID: initialization.MissionID, SessionID: session, MaxConcurrency: 1,
			CodexExecutable: git, NativeSocket: socket,
			WritableCodexProfile: t.TempDir(), ArtifactGitExecutable: git, WorkspaceWriters: true,
			WorkspacePrepareRoot: pool, WorkspacePrepareBase: revision,
			AllowArtifactWorkspace: true,
		}, activeGrant.Version)
		if err != nil {
			t.Fatal(err)
		}
		if out := call("coordinator_context"); !strings.Contains(out, `"workspace_preparation_delegated":true`) || !strings.Contains(out, `"artifact_workspace_delegated":true`) {
			t.Fatalf("delivery grant unavailable: %s", out)
		}
		if out := callStamped("coordinator_workspace_prepare", delivery.Version, map[string]any{"request_id": "cached-worktree"}); strings.Contains(out, `"error":`) || !strings.Contains(out, `\"state\":\"READY\"`) {
			t.Fatalf("cached worktree tool could not prepare a workspace under the delivery grant: %s", out)
		}
		if out := fixtureGitRun(t, git, repo, "worktree", "list", "--porcelain"); strings.Count(out, "worktree ") != 2 {
			t.Fatalf("expected exactly one prepared worktree: %s", out)
		}
		const prepareDocument = "cached-artifact-directory"
		if out := callStamped("coordinator_workspace_prepare", delivery.Version, map[string]any{
			"request_id": prepareDocument, "strategy": "ARTIFACT_DIRECTORY",
		}); strings.Contains(out, `"error":`) || !strings.Contains(out, `\"state\":\"READY\"`) {
			t.Fatalf("cached preparation tool could not prepare the document workspace: %s", out)
		}
		entries, err := os.ReadDir(pool)
		if err != nil || len(entries) != 2 {
			t.Fatalf("expected a worktree and one artifact directory: %v, %v", entries, err)
		}
		for _, entry := range entries {
			workspace, err := db.Workspace(manifest.ProjectID, entry.Name())
			if err != nil {
				t.Fatal(err)
			}
			if workspace.Strategy == "ARTIFACT_DIRECTORY" {
				if out := readDocument(delivery.Version, workspace.ID); !strings.Contains(out, `"error":`) || strings.Contains(out, "requires an artifact workspace grant") {
					t.Fatalf("granted document read must reach custody checks and reject unpreserved bytes: %s", out)
				}
			}
		}
		activeGrant, err = db.IssueCoordinatorWorkspaceCleanupGrant(manifest.ProjectID, delivery.MissionID, session, delivery.Version, git)
		if err != nil {
			t.Fatal(err)
		}
		if out := call("coordinator_context"); !strings.Contains(out, `"workspace_preparation_delegated":false`) {
			t.Fatalf("narrowed grant still delegates workspace preparation: %s", out)
		}
		if out := prepare(activeGrant.Version); !strings.Contains(out, "worktree preparation is unavailable") {
			t.Fatalf("cached worktree tool retained authority under cleanup-only grant: %s", out)
		}
		if out := readDocument(activeGrant.Version, "no-document"); !strings.Contains(out, "deliverable read requires an artifact workspace grant") {
			t.Fatalf("cached document tool retained authority under cleanup-only grant: %s", out)
		}
		if out := captureDocument(activeGrant.Version, "no-document", 1); !strings.Contains(out, "directory capture requires a delegated workspace") {
			t.Fatalf("cached capture tool retained authority under cleanup-only grant: %s", out)
		}
	}
	retained, err := activation.SelfEnroll(manifest, "12345678-abcd-7abc-8abc-123456789abc", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	transferred, _, err := activation.ApproveWithStableWorkspace(manifest, retained.Code, true)
	if err != nil {
		t.Fatal(err)
	}
	freshBinding, err := activation.BindCoordinator(repo)
	if err != nil || freshBinding.Workspace(reopened.Version) != workspace {
		t.Fatalf("transfer changed workspace: %v", err)
	}
	if err := db.ValidateCoordinatorGrant(activeGrant); err == nil {
		t.Fatal("previous enrollment still has a live grant")
	}
	rotated, err := db.CoordinatorGrant(manifest.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.IssueCoordinatorGrant(manifest.ProjectID, mission.MissionID, retained.SessionID, rotated.Version, 1); err != nil {
		t.Fatal(err)
	}
	newServer, err := openFollowingCoordinatorMCP(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer newServer.Store.Close()
	if out := coordinatorArtifactMCP(t, newServer, "tools/call", map[string]any{"name": "coordinator_context", "arguments": map[string]any{}}); !strings.Contains(out, `\"available\":true`) {
		t.Fatalf("transferred chat cannot read its grant: %s", out)
	}
	approve(transferred, "replacement-coordinator")
	if out := call("coordinator_context"); !strings.Contains(out, "stable coordinator enrollment changed") {
		t.Fatalf("stable workspace crossed an enrollment change: %s", out)
	}
}

func TestDisposableStableProjectReadMembership(t *testing.T) {
	_, repo, _ := committedArtifactTestRepository(t)
	t.Setenv("LOCALAPPDATA", t.TempDir())
	bootstrap, err := activation.Bootstrap(repo, "disposable")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := activation.SelfEnroll(bootstrap.Manifest, "fixture-coordinator", core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, err := activation.Approve(bootstrap.Manifest, pending.Code)
	if err != nil {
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
	primary, _, err := db.AdmitProjectTask(manifest.ProjectID, "Parser qualification", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	peer, peerTask, err := db.AdmitProjectTask(manifest.ProjectID, "Guide qualification", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	hidden, _, err := db.AdmitProjectTask(manifest.ProjectID, "Hidden qualification", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(manifest.ProjectID, primary.MissionID, "fixture-coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := binding.PrepareStableWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	server, err := openFollowingCoordinatorMCP(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Store.Close()
	call := func(name string, version int, args map[string]any) string {
		t.Helper()
		if version > 0 {
			args["grant_version"] = version
		}
		return coordinatorArtifactMCP(t, server, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	brief := func(version int) string { return call("coordinator_project_briefing", version, map[string]any{}) }
	if got := brief(grant.Version); !strings.Contains(got, primary.MissionID) || strings.Contains(got, peer.MissionID) {
		t.Fatal("unissued membership changed default scope", got)
	}
	issue := func(version, revision int, peers ...string) error {
		args := []string{"--project-root", repo, "--expected-version", fmt.Sprint(version), "--expected-membership-revision", fmt.Sprint(revision), "--confirm"}
		for _, id := range peers {
			args = append(args, "--peer-mission", id)
		}
		return runCoordinatorProjectReadMembership(args)
	}
	if err := issue(grant.Version, 0, peer.MissionID); err != nil {
		t.Fatal(err)
	}
	if err := issue(grant.Version, 0, hidden.MissionID); err == nil {
		t.Fatal("stale operator membership accepted")
	}
	if got := brief(grant.Version); !strings.Contains(got, "AUTHORIZED_MEMBERSHIP") || !strings.Contains(got, primary.MissionID) || !strings.Contains(got, peer.MissionID) || strings.Contains(got, hidden.MissionID) {
		t.Fatal("connected read membership wrong", got)
	}
	if got := call("coordinator_task_set_priority", grant.Version, map[string]any{"task_id": peerTask.ID, "expected_version": peerTask.Version, "priority": 10}); !strings.Contains(got, `"error"`) {
		t.Fatal("peer mutation did not fail", got)
	}
	if got := call("coordinator_rotate_mission", grant.Version, map[string]any{"mission_id": peer.MissionID, "request_id": "unapproved", "membership_revision": 1}); !strings.Contains(got, `"error"`) {
		t.Fatal("read membership alone authorized rotation", got)
	}
	if got := call("coordinator_project_read_membership", grant.Version, map[string]any{}); !strings.Contains(got, `"error"`) {
		t.Fatal("membership writer exposed by MCP", got)
	}
	for _, invalid := range []activation.Manifest{
		{Profile: "active", DispatchMode: "MANUAL"},
		{Profile: "disposable", DispatchMode: "ACTIVE"},
		{Profile: "disposable", DispatchMode: "MANUAL", LoopScheduleID: "wake"},
	} {
		if disposableProjectReadMembership(activation.CoordinatorBinding{Manifest: invalid, Database: binding.Database}, grant) {
			t.Fatal("nonqualification scope enabled")
		}
	}
	withNative := grant
	withNative.NativeSocket = filepath.Join(repo, "native.sock")
	if disposableProjectReadMembership(binding, withNative) {
		t.Fatal("native grant enabled disposable qualification")
	}
	activeBinding := binding
	activeBinding.Manifest.DispatchMode = "ACTIVE"
	activeBinding.Manifest.CanaryVerified = true
	activeBinding.Manifest.TaskCanaryVerified = true
	activeBinding.Manifest.NativeDelivery = "PASS"
	activeBinding.Manifest.Scheduler = "PASS"
	withNative.WorkspaceWriters = true
	withNative.CodexExecutable = filepath.Join(repo, "codex.exe")
	withNative.WorkspacePrepareRoot = repo
	if !disposableProjectReadMembership(activeBinding, withNative) {
		t.Fatal("verified active managed qualification denied read membership")
	}
	activeBinding.Manifest.TaskCanaryVerified = false
	if disposableProjectReadMembership(activeBinding, withNative) {
		t.Fatal("unverified active managed qualification enabled read membership")
	}
	next, err := db.IssueCoordinatorGrant(manifest.ProjectID, peer.MissionID, "fixture-coordinator", grant.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := brief(grant.Version); !strings.Contains(got, `"error"`) {
		t.Fatal("displaced coordinator stamp read succeeded", got)
	}
	call("coordinator_context", 0, map[string]any{})
	if got := brief(next.Version); !strings.Contains(got, peer.MissionID) || strings.Contains(got, primary.MissionID) {
		t.Fatal("replacement inherited membership", got)
	}
	if err := issue(grant.Version, 1, peer.MissionID); err == nil {
		t.Fatal("displaced operator grant issued membership")
	}
	if err := issue(next.Version, 0, primary.MissionID); err != nil {
		t.Fatal(err)
	}
	if got := brief(next.Version); !strings.Contains(got, "AUTHORIZED_MEMBERSHIP") || !strings.Contains(got, primary.MissionID) || !strings.Contains(got, peer.MissionID) {
		t.Fatal("replacement membership unavailable", got)
	}
	if err := issue(next.Version, 1); err != nil {
		t.Fatal(err)
	}
	if got := brief(next.Version); strings.Contains(got, primary.MissionID) || !strings.Contains(got, peer.MissionID) {
		t.Fatal("revoked membership remained visible", got)
	}
}
