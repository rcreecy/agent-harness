package main

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/mcp"
	"agent-harness/internal/store"
)

func TestOpenEndedIntegrationGrantRequiresPinnedRecipe(t *testing.T) {
	originalArgs := os.Args
	t.Cleanup(func() { os.Args = originalArgs })
	os.Args = []string{"agent-harness", "coordinator", "enable", "--expected-version", "0", "--max-concurrency", "1",
		"--allow-open-ended-git", "--allow-team-artifact-admission", "--allow-workspace-capture", "--workspace-writers",
		"--mission", "mission", "--worker-socket", "socket", "--dispatch-codex", "codex", "--artifact-git", "git",
		"--writable-worker-profile", "private", "--snapshot-reviewer-profile", "private", "--workspace-base", "base",
		"--workspace-pool", "pool", "--integration-target", "refs/heads/agent-harness/fixture", "--allow-integration-acceptance", "--confirm"}
	if err := runCoordinator(); err == nil || !strings.Contains(err.Error(), "requires a pinned --integration-recipe") {
		t.Fatalf("open-ended integration grant did not enforce the recipe before setup: %v", err)
	}
}

func TestIntegrationVerifiesCombinedRevisionAndRetainsRejectedWork(t *testing.T) {
	f := newWorkspaceFixture(t)
	const target = "refs/heads/agent-harness/fixture-integration"
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base)
	cli := func(op string, out io.Writer, args ...string) error {
		return runIntegration(op, append([]string{"--project-root", f.repo, "--git", f.git}, args...), out)
	}
	record := func(op string, args ...string) store.IntegrationCandidate {
		t.Helper()
		var out bytes.Buffer
		if err := cli(op, &out, args...); err != nil {
			t.Fatal(err)
		}
		var result store.IntegrationCandidate
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.ID == "" {
			t.Fatalf("invalid integration record: %q, %v", out.String(), err)
		}
		return result
	}
	inputs := func(request string, a, b store.Workspace) []string {
		return []string{"--mission", f.mission, "--request-id", request, "--left", a.ID, "--right", b.ID, "--target", target, "--base", f.base, "--confirm"}
	}
	left := preserveIntegrationFixture(t, f, "increase-a", "a.txt", "7")
	right := preserveIntegrationFixture(t, f, "increase-b", "b.txt", "6")
	remediation := preserveIntegrationFixture(t, f, "limit-b", "b.txt", "3")
	conflict := preserveIntegrationFixture(t, f, "conflict-a", "a.txt", "2")
	if c := record("prepare", inputs("text-conflict", left, conflict)...); c.State != "CONFLICT" || c.Revision != "" {
		t.Fatalf("textual overlap was not classified: %+v", c)
	}
	fixtureGitRun(t, f.git, f.repo, "config", "merge.fixture.driver", "false")
	if err := cli("prepare", io.Discard, inputs("custom-driver", left, right)...); err == nil || !strings.Contains(err.Error(), "custom merge behavior") {
		t.Fatalf("configured merge driver was not excluded: %v", err)
	}
	fixtureGitRun(t, f.git, f.repo, "config", "--unset", "merge.fixture.driver")
	injector, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	if _, err := injector.Exec(`CREATE TRIGGER fixture_interrupt_integration BEFORE UPDATE OF state ON integration_candidates
		WHEN NEW.state='READY' BEGIN SELECT RAISE(ABORT,'fixture interrupts integration finalization'); END`); err != nil {
		t.Fatal(err)
	}
	if err := cli("prepare", io.Discard, inputs("combined", left, right)...); err == nil {
		t.Fatal("expected interrupted finalization")
	}
	pending, found, err := f.db.IntegrationRequest(f.binding.Manifest.ProjectID, "combined")
	if err != nil || !found || pending.State != "PENDING" || fixtureGitRun(t, f.git, f.repo, "rev-parse", pending.Ref()) != pending.Revision {
		t.Fatalf("lost combined reservation or ref: %+v, %v", pending, err)
	}
	if err := cli("verify", io.Discard, "--id", pending.ID, "--revision", pending.Revision, "--evidence", "fixture-test", "--pass", "--confirm"); err == nil {
		t.Fatal("verification resumed an unfinished preparation effect")
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_interrupt_integration`); err != nil {
		t.Fatal(err)
	}
	combined := record("prepare", inputs("combined", left, right)...)
	if combined.State != "READY" || combined.ID != pending.ID || combined.Revision != pending.Revision {
		t.Fatalf("replay changed combined revision: %+v", combined)
	}
	semanticPass := func(revision string) bool {
		t.Helper()
		sum := 0
		for _, name := range []string{"a.txt", "b.txt"} {
			tree := fixtureGitRun(t, f.git, f.repo, "ls-tree", "--name-only", revision, "--", name)
			if tree == "" {
				continue
			}
			n, err := strconv.Atoi(fixtureGitRun(t, f.git, f.repo, "show", revision+":"+name))
			if err != nil {
				t.Fatal(err)
			}
			sum += n
		}
		return sum <= 10
	}
	if !semanticPass(combined.LeftRevision) || !semanticPass(combined.RightRevision) || semanticPass(combined.Revision) {
		t.Fatal("expected individually passing changes with a failing combined semantic check")
	}
	verify := func(c store.IntegrationCandidate, outcome string) store.IntegrationCandidate {
		return record("verify", "--id", c.ID, "--revision", c.Revision, "--evidence", "fixture-sum-check:"+c.Revision, outcome, "--confirm")
	}
	if bad := verify(combined, "--fail"); bad.State != "REJECTED" {
		t.Fatalf("combined failure was not retained: %+v", bad)
	}
	promoteArgs := func(c store.IntegrationCandidate) []string {
		return []string{"--id", c.ID, "--target", c.TargetRef, "--base", c.TargetRevision, "--revision", c.Revision, "--confirm", "--confirm-exclusive-git-custody"}
	}
	if err := cli("promote", io.Discard, promoteArgs(combined)...); err == nil {
		t.Fatal("failed combined revision was eligible for promotion")
	}
	corrected := record("prepare", inputs("remediated", left, remediation)...)
	if corrected.Revision == combined.Revision || !semanticPass(corrected.Revision) {
		t.Fatal("remediated exact combined revision did not pass")
	}
	if ok := verify(corrected, "--pass"); ok.State != "VERIFIED" {
		t.Fatalf("combined pass was not retained: %+v", ok)
	}
	drift := record("prepare", inputs("drift", left, remediation)...)
	if ok := verify(drift, "--pass"); ok.State != "VERIFIED" {
		t.Fatalf("drift fixture failed prior verification: %+v", ok)
	}
	uncertain := verify(record("prepare", inputs("unsent", left, remediation)...), "--pass")
	if _, err := f.db.TransitionIntegrationCandidate(uncertain, "PROMOTING", uncertain.Evidence); err != nil {
		t.Fatal(err)
	}
	if err := cli("promote", io.Discard, promoteArgs(uncertain)...); err == nil || !strings.Contains(err.Error(), "remains unconfirmed") {
		t.Fatalf("unconfirmed prior promotion could send again: %v", err)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", target); got != f.base {
		t.Fatal("ordinary replay overwrote the original target base")
	}
	if err := cli("promote", io.Discard, promoteArgs(corrected)...); err == nil {
		t.Fatal("another candidate bypassed the unresolved target promotion")
	}
	if abandoned := record("abandon-promotion", append(promoteArgs(uncertain), "--evidence", "fixture-inspected-original-base")...); abandoned.State != "ABANDONED" {
		t.Fatalf("explicit disposition did not settle the pending target: %+v", abandoned)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, combined.LeftRevision, f.base)
	if stale := record("promote", promoteArgs(drift)...); stale.State != "STALE" {
		t.Fatalf("drifted target was accepted: %+v", stale)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD"); got != f.base {
		t.Fatal("integration moved the primary checkout")
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", target); got != combined.LeftRevision {
		t.Fatal("integration moved the target")
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base, combined.LeftRevision)
	checkedOut := filepath.Join(f.parent, "checked-integration")
	fixtureGitRun(t, f.git, f.repo, "worktree", "add", checkedOut, "agent-harness/fixture-integration")
	if err := cli("promote", io.Discard, promoteArgs(corrected)...); err == nil || !strings.Contains(err.Error(), "unchecked-out") {
		t.Fatalf("attached branch was eligible: %v", err)
	}
	fixtureGitRun(t, f.git, f.repo, "worktree", "remove", checkedOut)
	if _, err := injector.Exec(`CREATE TRIGGER fixture_interrupt_promotion BEFORE UPDATE OF state ON integration_candidates
		WHEN NEW.state='PROMOTED' BEGIN SELECT RAISE(ABORT,'fixture interrupts promotion finalization'); END`); err != nil {
		t.Fatal(err)
	}
	if err := cli("promote", io.Discard, promoteArgs(corrected)...); err == nil {
		t.Fatal("promotion ignored lost bookkeeping")
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", target); got != corrected.Revision {
		t.Fatal("conditional target update was not observed")
	}
	if p := record("status", "--id", corrected.ID); p.State != "PROMOTING" {
		t.Fatalf("interrupted promotion was not durable: %+v", p)
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_interrupt_promotion`); err != nil {
		t.Fatal(err)
	}
	if p := record("promote", promoteArgs(corrected)...); p.State != "PROMOTED" || p.Revision != corrected.Revision {
		t.Fatalf("promotion replay lost the observed target update: %+v", p)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD"); got != f.base {
		t.Fatal("promotion moved the primary checkout")
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", combined.Ref()); got != combined.Revision {
		t.Fatal("rejected combined proof was lost")
	}
	const observer = "fixture-integration-observer"
	if err := f.db.EnrollSessionForProject(observer, f.binding.Manifest.ProjectID); err != nil {
		t.Fatal(err)
	}
	grant, err := f.db.IssueCoordinatorGrant(f.binding.Manifest.ProjectID, f.mission, observer, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	server := mcp.Server{Store: f.db, Project: grant.ProjectID, Coordinator: &grant}
	var reply bytes.Buffer
	if err := server.Serve(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"coordinator_integration_candidates","arguments":{}}}`+"\n"), &reply); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reply.String(), corrected.ID) || !strings.Contains(reply.String(), "PROMOTED") || !strings.Contains(reply.String(), "UNOBSERVED") {
		t.Fatalf("coordinator could not read the historical local integration disposition: %s", reply.String())
	}
	t.Logf("combined %s failed the semantic gate; remediated %s passed; candidate %s was marked stale after target drift", combined.Revision, corrected.Revision, drift.Revision)
}

func TestOpenEndedPromotionChecksRefsInTargetTransaction(t *testing.T) {
	f := newWorkspaceFixture(t)
	w := preserveIntegrationFixture(t, f, "open-ended-promotion", "a.txt", "7")
	source := "refs/agent-harness/candidates/" + w.ID
	left := fixtureGitRun(t, f.git, f.repo, "rev-parse", source)
	combined := fixtureGitRun(t, f.git, f.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
		"-c", "commit.gpgSign=false", "commit-tree", left+"^{tree}", "-p", left, "-m", "combined fixture")
	c := store.IntegrationCandidate{
		ID: "1b0295c0-0000-4000-8000-000000000000", LeftWorkspace: w.ID, LeftRevision: left,
		TargetRef: "refs/heads/agent-harness/open-ended-fixture", TargetRevision: f.base, Revision: combined,
	}
	g := committedArtifactGit{executable: f.git, root: f.repo}
	set := func(ref, revision string) { fixtureGitRun(t, f.git, f.repo, "update-ref", "--no-deref", ref, revision) }
	set(c.TargetRef, f.base)
	set(c.Ref(), combined)
	for _, drift := range []struct{ ref, original, moved string }{
		{source, left, f.base}, {c.Ref(), combined, f.base}, {c.TargetRef, f.base, left},
	} {
		t.Run(drift.ref, func(t *testing.T) {
			set(drift.ref, drift.moved)
			defer set(drift.ref, drift.original)
			before := fixtureGitRun(t, f.git, f.repo, "rev-parse", c.TargetRef)
			if err := updateOpenEndedIntegrationTarget(g, c); err == nil {
				t.Fatal("promotion accepted a moved ref")
			}
			if after := fixtureGitRun(t, f.git, f.repo, "rev-parse", c.TargetRef); after != before {
				t.Fatalf("failed promotion changed target from %s to %s", before, after)
			}
		})
		t.Run("symbolic/"+drift.ref, func(t *testing.T) {
			const alias = "refs/heads/agent-harness/promotion-alias"
			set(alias, drift.original)
			fixtureGitRun(t, f.git, f.repo, "symbolic-ref", drift.ref, alias)
			defer set(drift.ref, drift.original)
			if err := updateOpenEndedIntegrationTarget(g, c); err == nil {
				t.Fatal("promotion accepted a symbolic ref resolving to the expected revision")
			}
			if got := fixtureGitRun(t, f.git, f.repo, "symbolic-ref", drift.ref); got != alias {
				t.Fatalf("failed promotion rewrote symbolic ref to %s", got)
			}
			if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", c.TargetRef); got != f.base {
				t.Fatalf("failed promotion moved target to %s", got)
			}
		})
	}
	if err := updateOpenEndedIntegrationTarget(g, c); err != nil {
		t.Fatal(err)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", c.TargetRef); got != combined {
		t.Fatalf("promotion moved target to %s, want %s", got, combined)
	}
}

func preserveIntegrationFixture(t *testing.T, f workspaceFixture, request, name, value string) store.Workspace {
	t.Helper()
	w := f.prepare(t, request)
	if err := os.WriteFile(filepath.Join(w.Directory, name), []byte(value+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, f.git, w.Directory, "add", "--", name)
	fixtureGitRun(t, f.git, w.Directory, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "--quiet", "-m", request)
	rev := fixtureGitRun(t, f.git, w.Directory, "rev-parse", "HEAD")
	f.run(t, "preserve-candidate", "--id", w.ID, "--revision", rev, "--confirm")
	return w
}

func TestCoordinatorPreparesIntegrationThroughMCP(t *testing.T) {
	f := newWorkspaceFixture(t)
	project := f.binding.Manifest.ProjectID
	const coordinator = "fixture-integration-coordinator"
	enrollment, err := activation.SelfEnroll(f.binding.Manifest, coordinator, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(f.binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	const target = "refs/heads/agent-harness/mcp-integration"
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base)
	left := preserveIntegrationFixture(t, f, "left", "worker-left.txt", "left")
	right := preserveIntegrationFixture(t, f, "right", "worker-right.txt", "right")
	foreign := f
	foreign.mission = core.NewID()
	if err := f.db.Admit(core.Mission{ProjectID: project, MissionID: foreign.mission, Objective: "Foreign integration work", Authority: "fixture", PolicyVersion: 1},
		core.Task{ID: core.NewID(), MissionID: foreign.mission, Objective: "Foreign task", RequiredGate: "TEST", Version: 1}); err != nil {
		t.Fatal(err)
	}
	other := preserveIntegrationFixture(t, foreign, "foreign", "worker-foreign.txt", "foreign")
	open := func(grant store.CoordinatorGrant) *mcp.Server {
		t.Helper()
		workspace, err := f.binding.PrepareWorkspace(grant.Version)
		if err != nil {
			t.Fatal(err)
		}
		t.Chdir(workspace)
		server, err := openCoordinatorMCP(f.repo, grant.Version)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Store.Close() })
		return server
	}
	const tool = "coordinator_integration_prepare"
	const inputTool = "coordinator_integration_inputs"
	noArgs := map[string]any{}
	args := map[string]any{"request_id": "mcp-combine", "left_workspace_id": left.ID, "right_workspace_id": right.ID, "target_revision": f.base}
	call := func(s *mcp.Server, name string, args map[string]any) string {
		t.Helper()
		return coordinatorArtifactMCP(t, s, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	requireError := func(s *mcp.Server, detail string) {
		t.Helper()
		if out := call(s, tool, args); !strings.Contains(out, `"error":`) || !strings.Contains(out, detail) {
			t.Fatalf("expected %q: %s", detail, out)
		}
	}
	artifact, err := f.db.IssueCoordinatorArtifactGrant(project, f.mission, coordinator, 0, 2, "", "", f.git, false)
	if err != nil {
		t.Fatal(err)
	}
	unscoped := open(artifact)
	if out := coordinatorArtifactMCP(t, unscoped, "tools/list", nil); strings.Contains(out, tool) {
		t.Fatal("artifact grant unexpectedly exposed integration preparation")
	}
	requireError(unscoped, "unavailable")
	if out := call(unscoped, inputTool, noArgs); !strings.Contains(out, "unavailable") {
		t.Fatalf("artifact-only grant could discover integration inputs: %s", out)
	}
	originalArgs := os.Args
	t.Cleanup(func() { os.Args = originalArgs })
	enable := func(version int, target string) error {
		os.Args = []string{"agent-harness", "coordinator", "enable", "--project-root", f.repo,
			"--mission", f.mission, "--expected-version", strconv.Itoa(version), "--max-concurrency", "2", "--artifact-git", f.git,
			"--integration-target", target, "--confirm"}
		return runCoordinator()
	}
	if err := enable(artifact.Version, "refs/heads/main"); err == nil {
		t.Fatal("CLI accepted an ordinary project branch")
	}
	if err := enable(artifact.Version, target); err != nil {
		t.Fatal(err)
	}
	grant, err := f.db.CoordinatorGrant(project)
	if err != nil || grant.IntegrationTarget != target {
		t.Fatalf("CLI did not persist the declared target: %+v, %v", grant, err)
	}
	s := open(grant)
	if out := coordinatorArtifactMCP(t, s, "tools/list", nil); !strings.Contains(out, tool) {
		t.Fatalf("integration grant omitted its tool: %s", out)
	}
	if out := call(s, "coordinator_context", map[string]any{}); !strings.Contains(out, `\"integration_preparation_delegated\":true`) || !strings.Contains(out, target) {
		t.Fatalf("integration authority absent from context: %s", out)
	}
	if out := call(s, inputTool, noArgs); !strings.Contains(out, f.base) || !strings.Contains(out, left.ID) || !strings.Contains(out, right.ID) ||
		strings.Contains(out, other.ID) || !strings.Contains(out, "RECORDED_PRESERVATION") || !strings.Contains(out, "OBSERVED") {
		t.Fatalf("input inventory did not report the observed target and scoped recorded candidates: %s", out)
	}
	if out := call(s, inputTool, map[string]any{"target_ref": "refs/heads/main"}); !strings.Contains(out, "takes no arguments") {
		t.Fatalf("input inventory accepted a client-selected ref: %s", out)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", "-d", target, f.base)
	if out := call(s, inputTool, noArgs); !strings.Contains(out, "no confirmed direct local revision") {
		t.Fatalf("missing target was presented as known: %s", out)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base)
	args["target_ref"] = "refs/heads/main"
	requireError(s, "requires a request")
	delete(args, "target_ref")
	args["right_workspace_id"] = other.ID
	requireError(s, "same repository, mission and pinned target base")
	args["right_workspace_id"] = right.ID
	if _, found, err := f.db.IntegrationRequest(project, "mcp-combine"); err != nil || found {
		t.Fatalf("rejected requests persisted a reservation: %t, %v", found, err)
	}
	injector, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	if _, err := injector.Exec(`CREATE TRIGGER fixture_interrupt_mcp_integration BEFORE UPDATE OF state ON integration_candidates
		WHEN NEW.state='READY' BEGIN SELECT RAISE(ABORT,'fixture interrupts MCP finalization'); END`); err != nil {
		t.Fatal(err)
	}
	requireError(s, "fixture interrupts MCP finalization")
	pending, found, err := f.db.IntegrationRequest(project, "mcp-combine")
	if err != nil || !found || pending.State != "PENDING" || fixtureGitRun(t, f.git, f.repo, "rev-parse", pending.Ref()) != pending.Revision {
		t.Fatalf("pending candidate was not preserved: %+v, %v", pending, err)
	}
	if _, err := injector.Exec("DROP TRIGGER fixture_interrupt_mcp_integration"); err != nil {
		t.Fatal(err)
	}
	if err := enable(grant.Version, target); err != nil {
		t.Fatal(err)
	}
	newGrant, err := f.db.CoordinatorGrant(project)
	if err != nil || newGrant.Version <= grant.Version {
		t.Fatalf("replacement grant was not issued: %+v, %v", newGrant, err)
	}
	requireError(s, "stale")
	if out := call(s, inputTool, noArgs); !strings.Contains(out, `"error":`) || !strings.Contains(out, "stale") {
		t.Fatalf("replaced grant retained input discovery: %s", out)
	}
	replacement := open(newGrant)
	for i := 0; i < 2; i++ {
		if out := call(replacement, tool, args); strings.Contains(out, `"error":`) || !strings.Contains(out, `\"state\":\"READY\"`) ||
			!strings.Contains(out, pending.ID) || !strings.Contains(out, pending.Revision) {
			t.Fatalf("same request failed to recover exact candidate: %s", out)
		}
	}
	args["right_workspace_id"] = other.ID
	requireError(replacement, "bound to different inputs")
	args["right_workspace_id"] = right.ID
	args["request_id"] = "mcp-base-drift"
	lock := filepath.Join(f.repo, ".git", filepath.FromSlash(target+".lock"))
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	requireError(replacement, "combined revision reference could not be confirmed")
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	fenced, found, err := f.db.IntegrationRequest(project, "mcp-base-drift")
	if err != nil || !found || fenced.State != "PENDING" {
		t.Fatalf("target lock failure did not preserve the pending request: %+v, %v", fenced, err)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, pending.LeftRevision, f.base)
	requireError(replacement, "differs from the pinned revision")
	if out := call(replacement, inputTool, noArgs); !strings.Contains(out, pending.LeftRevision) || !strings.Contains(out, `\"inputs\":[]`) ||
		!strings.Contains(out, left.ID) || !strings.Contains(out, right.ID) || !strings.Contains(out, "other_base_inputs") || !strings.Contains(out, "UNVERIFIED") {
		t.Fatalf("input discovery failed to expose other-base candidates as unverified: %s", out)
	}
	if ref, err := workspaceCandidateRef(committedArtifactGit{executable: f.git, root: f.repo}, fenced.Ref()); err != nil || ref != "" {
		t.Fatalf("blocked or stale target permitted an exact candidate ref: %q, %v", ref, err)
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base, pending.LeftRevision)
	if fixtureGitRun(t, f.git, f.repo, "rev-parse", target) != f.base || fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD") != f.base {
		t.Fatal("delegated preparation advanced a branch")
	}
	for path, want := range map[string]string{"worker-left.txt": "left", "worker-right.txt": "right"} {
		if got := fixtureGitRun(t, f.git, f.repo, "show", pending.Revision+":"+path); got != want {
			t.Fatalf("combined commit lacks %s: %q", path, got)
		}
	}
	t.Logf("grant %d reserved %s, grant %d recovered exact candidate %s at %s, target and HEAD held at %s", grant.Version, pending.ID, newGrant.Version, pending.Ref(), pending.Revision, f.base)
}
