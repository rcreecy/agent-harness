package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestProtectedLatePromotionRecovery(t *testing.T) {
	f := newWorkspaceFixture(t)
	project := f.binding.Manifest.ProjectID
	const session = "protected-recovery-coordinator"
	if _, err := f.db.SetProjectConcurrency(project, 1, 3); err != nil {
		t.Fatal(err)
	}
	enrollment, err := activation.SelfEnroll(f.binding.Manifest, session, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(f.binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	const ref = "refs/heads/agent-harness/protected-recovery"
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base)
	left, first := prepareIntegrationArtifactInput(t, f, "one.txt", "first")
	right, second := prepareIntegrationArtifactInput(t, f, "two.txt", "second")
	guide, _ := prepareIntegrationArtifactInput(t, f, "guide.txt", "guide")
	c := prepareIntegrationCheckFixture(t, f, ref, "prior-pair", left, right)
	grant, err := f.db.IssueCoordinatorIntegrationGrant(store.CoordinatorGrant{ProjectID: project, MissionID: f.mission, SessionID: session,
		MaxConcurrency: 2, ArtifactGitExecutable: f.git, IntegrationTarget: ref, AllowIntegrationAccept: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := f.binding.PrepareWorkspace(grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	g := committedArtifactGit{executable: f.git, root: f.repo}
	c, err = verifyIntegration(f.db, g, c, true, "independent pair verification")
	if err != nil {
		t.Fatal(err)
	}
	c, err = promoteIntegration(f.db, g, c)
	if err != nil || c.State != "PROMOTED" {
		t.Fatalf("prior promotion: %+v %v", c, err)
	}
	successor, err := prepareCoordinatorIntegration(f.db, f.binding, grant, "guide-successor", guide.ID, "", c.Revision)
	if err != nil || successor.State != "READY" {
		t.Fatalf("successor preparation: %+v %v", successor, err)
	}
	successor, err = verifyIntegration(f.db, g, successor, true, "independent successor verification")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := promoteIntegration(f.db, g, successor); err == nil || !strings.Contains(err.Error(), "accept the previous") {
		t.Fatalf("advanced target before prior acceptance: %v", err)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", ref); got != c.Revision {
		t.Fatal("blocked promotion moved target")
	}
	// Seed the exact legacy ordering defect only in this disposable fixture.
	inject, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	if _, err := inject.Exec(`UPDATE integration_candidates SET state='PROMOTED' WHERE id=?`, successor.ID); err != nil {
		t.Fatal(err)
	}
	successor.State = "PROMOTED"
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, successor.Revision, c.Revision)
	if _, err := acceptCoordinatorIntegration(f.db, f.binding, grant, c.ID, c.Revision, false); err == nil {
		t.Fatal("ordinary acceptance accepted a stale target")
	}
	var recover = func(version int, successorID, successorRevision string) (store.IntegrationAcceptance, error) {
		var out strings.Builder
		err := runIntegration("recover-acceptance", []string{"--project-root", f.repo, "--git", f.git, "--id", c.ID, "--revision", c.Revision,
			"--successor-id", successorID, "--successor-revision", successorRevision, "--expected-grant", fmt.Sprint(version),
			"--confirm", "--confirm-exclusive-git-custody"}, &out)
		var result store.IntegrationAcceptance
		if err == nil {
			err = json.Unmarshal([]byte(out.String()), &result)
		}
		return result, err
	}
	if _, err := recover(grant.Version, successor.ID, successor.Revision); err == nil {
		t.Fatal("recovered through unaccepted successor")
	}
	if _, err := acceptCoordinatorIntegration(f.db, f.binding, grant, successor.ID, successor.Revision, false); err != nil {
		t.Fatal(err)
	}
	if _, err := recover(grant.Version+1, successor.ID, successor.Revision); err == nil {
		t.Fatal("recovered under wrong grant")
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base, successor.Revision)
	if _, err := recover(grant.Version, successor.ID, successor.Revision); err == nil {
		t.Fatal("recovered after external target movement")
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, successor.Revision, f.base)
	fixtureGitRun(t, f.git, f.repo, "update-ref", successor.Ref(), f.base, successor.Revision)
	if _, err := recover(grant.Version, successor.ID, successor.Revision); err == nil {
		t.Fatal("recovered after successor ref changed")
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", successor.Ref(), successor.Revision, f.base)
	leftRef := "refs/agent-harness/candidates/" + left.ID
	fixtureGitRun(t, f.git, f.repo, "update-ref", leftRef, f.base, c.LeftRevision)
	if _, err := recover(grant.Version, successor.ID, successor.Revision); err == nil {
		t.Fatal("recovered after source capture ref changed")
	}
	fixtureGitRun(t, f.git, f.repo, "update-ref", leftRef, c.LeftRevision, f.base)
	if _, err := inject.Exec(`INSERT INTO runtime_state(key,value) VALUES('restore_pending','1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := recover(grant.Version, successor.ID, successor.Revision); err == nil || !strings.Contains(err.Error(), "restore custody") {
		t.Fatalf("recovered under restore fence: %v", err)
	}
	if _, err := inject.Exec(`DELETE FROM runtime_state WHERE key='restore_pending'`); err != nil {
		t.Fatal(err)
	}
	if _, err := inject.Exec(`CREATE TRIGGER fail_late_second BEFORE INSERT ON committed_artifact_verifications WHEN NEW.task_id='` + second.ID + `' BEGIN SELECT RAISE(ABORT,'fixture interrupts recovery'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := recover(grant.Version, successor.ID, successor.Revision); err == nil || !strings.Contains(err.Error(), "fixture interrupts recovery") {
		t.Fatalf("failed recovery write did not roll back: %v", err)
	}
	for _, task := range []core.Task{first, second} {
		if state, err := f.db.StatusForProject(task.ID, project); err != nil || state["state"] != core.Verifying {
			t.Fatalf("failed recovery changed task: %+v %v", state, err)
		}
	}
	if _, err := inject.Exec(`DROP TRIGGER fail_late_second`); err != nil {
		t.Fatal(err)
	}
	accepted, err := recover(grant.Version, successor.ID, successor.Revision)
	if err != nil || accepted.Revision != c.Revision || accepted.LeftEvidence == "" || accepted.RightEvidence == "" {
		t.Fatalf("protected recovery: %+v %v", accepted, err)
	}
	if again, err := recover(grant.Version, successor.ID, successor.Revision); err != nil || again != accepted {
		t.Fatalf("replay changed recovery: %+v %v", again, err)
	}
	for _, task := range []core.Task{first, second} {
		if state, err := f.db.StatusForProject(task.ID, project); err != nil || state["state"] != core.Accepted {
			t.Fatalf("recovery failed to accept task: %+v %v", state, err)
		}
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", ref); got != successor.Revision {
		t.Fatal("recovery moved final target")
	}
}

func TestCoordinatorAcceptsExactPromotedArtifactPair(t *testing.T) {
	f := newWorkspaceFixture(t)
	project := f.binding.Manifest.ProjectID
	const session = "integration-acceptance-coordinator"
	enrollment, err := activation.SelfEnroll(f.binding.Manifest, session, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(f.binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	const ref = "refs/heads/agent-harness/artifact-acceptance"
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base)
	left, first := prepareIntegrationArtifactInput(t, f, "one.txt", "first")
	right, second := prepareIntegrationArtifactInput(t, f, "two.txt", "second")
	_, dependent, err := f.db.AdmitTaskForMission(project, f.mission, "Consume both validated files", "TEST", core.RoleImplementation,
		[]string{first.ID, second.ID})
	if err != nil {
		t.Fatal(err)
	}
	combined := prepareIntegrationCheckFixture(t, f, ref, "combined-worker-artifacts", left, right)
	verification := "fixture-independent-combined-test"
	proposal := store.CoordinatorGrant{ProjectID: project, MissionID: f.mission, SessionID: session,
		MaxConcurrency: 2, ArtifactGitExecutable: f.git, IntegrationTarget: ref}
	preparation, err := f.db.IssueCoordinatorIntegrationGrant(proposal, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.CoordinatorIntegrationAcceptance(preparation, combined.ID, combined.Revision); err == nil || !strings.Contains(err.Error(), "delegation") {
		t.Fatalf("existing preparation grant acquired acceptance authority: %v", err)
	}
	proposal.AllowIntegrationAccept = true
	grant, err := f.db.IssueCoordinatorIntegrationGrant(proposal, preparation.Version)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := f.binding.PrepareWorkspace(grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	s, err := openCoordinatorMCP(f.repo, grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Store.Close() })
	const tool = "coordinator_integration_accept"
	args := map[string]any{"candidate_id": combined.ID, "candidate_revision": combined.Revision}
	call := func() string {
		return coordinatorArtifactMCP(t, s, "tools/call", map[string]any{"name": tool, "arguments": args})
	}
	refuse := func(reason string) {
		t.Helper()
		if reply := call(); !strings.Contains(reply, `"error":`) || !strings.Contains(reply, reason) {
			t.Fatalf("expected %q: %s", reason, reply)
		}
	}
	assertState := func(task core.Task, expected string) {
		t.Helper()
		if state, err := f.db.StatusForProject(task.ID, project); err != nil || state["state"] != expected {
			t.Fatalf("task %s expected %s: %+v, %v", task.ID, expected, state, err)
		}
	}
	refuse("exact promoted candidate")
	if out := coordinatorArtifactMCP(t, s, "tools/call", map[string]any{"name": "coordinator_integration_accept_and_continue", "arguments": args}); !strings.Contains(out, "requires a delegated managed native capacity route") {
		t.Fatalf("acceptance-only grant exposed continuation: %s", out)
	}
	cli := func(op string, extras ...string) {
		t.Helper()
		if err := runIntegration(op, append([]string{"--project-root", f.repo, "--git", f.git, "--id", combined.ID,
			"--revision", combined.Revision, "--confirm"}, extras...), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX"); codex != "" {
		exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		binary, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		const check = `$ErrorActionPreference='Stop'; $r=$env:AGENT_HARNESS_CHECK_SNAPSHOT; if (([IO.File]::ReadAllText([IO.Path]::Combine($r,'one.txt')) -eq 'first') -and ([IO.File]::ReadAllText([IO.Path]::Combine($r,'two.txt')) -eq 'second')) { exit 0 }; exit 7`
		cli("check", "--snapshot-root", f.parent, "--confirm-snapshot-custody", "--codex", codex, "--recipe-exe", exe,
			"--recipe-exe-sha256", fmt.Sprintf("%x", sha256.Sum256(binary)), "--recipe-arg=-NoProfile", "--recipe-arg=-NonInteractive", "--recipe-arg=-Command",
			"--recipe-arg="+check, "--failure-exit-code", "7")
		record, found, err := f.db.IntegrationCheckEvidence(combined)
		if err != nil || !found || record.ExitCode != 0 {
			t.Fatalf("installed native verification did not supply passing evidence: %+v, %v", record, err)
		}
		verification = record.ID
	} else {
		cli("verify", "--evidence", verification, "--pass")
	}
	refuse("exact promoted candidate")
	cli("promote", "--target", ref, "--base", f.base, "--confirm-exclusive-git-custody")
	args["candidate_revision"] = combined.LeftRevision
	refuse("exact promoted candidate")
	args["candidate_revision"] = combined.Revision
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base, combined.Revision)
	refuse("no longer points to the promoted revision")
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, combined.Revision, f.base)
	g := committedArtifactGit{executable: f.git, root: f.repo}
	if err := holdIntegrationRefs(g, combined, func(stillHeld func() error) error {
		for _, name := range []string{ref, combined.Ref()} {
			if _, err := g.workspaceGit(2048, "update-ref", "--no-deref", name, f.base, combined.Revision); err == nil {
				return fmt.Errorf("ordinary Git update escaped the verification lock for %s", name)
			}
		}
		return stillHeld()
	}); err != nil {
		t.Fatal(err)
	}
	inject, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	if _, err := inject.Exec(`CREATE TRIGGER fail_second_artifact BEFORE INSERT ON committed_artifact_verifications
		WHEN NEW.task_id='` + second.ID + `' BEGIN SELECT RAISE(ABORT,'fixture interrupts second acceptance'); END`); err != nil {
		t.Fatal(err)
	}
	refuse("fixture interrupts second acceptance")
	assertState(first, core.Verifying)
	assertState(second, core.Verifying)
	assertState(dependent, core.Pending)
	if _, err := inject.Exec(`DROP TRIGGER fail_second_artifact`); err != nil {
		t.Fatal(err)
	}
	accepted := call()
	if strings.Contains(accepted, `"error":`) || !strings.Contains(accepted, "left_evidence_id") ||
		!strings.Contains(accepted, "right_evidence_id") || !strings.Contains(accepted, verification) {
		t.Fatalf("acceptance did not return linked evidence: %s", accepted)
	}
	assertState(first, core.Accepted)
	assertState(second, core.Accepted)
	assertState(dependent, core.Ready)
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base, combined.Revision)
	if replay := call(); replay != accepted {
		t.Fatalf("durable acceptance replay changed after subsequent branch movement: %s", replay)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD"); got != f.base {
		t.Fatal("acceptance moved the primary checkout")
	}
	t.Logf("accepted both inputs and released %s for promoted revision %s: %s", dependent.ID, combined.Revision, accepted)
}

func TestCoordinatorAcceptsExactPromotedArtifactSingle(t *testing.T) {
	t.Run("unchanged target", func(t *testing.T) { acceptPromotedArtifactSingle(t, false) })
	t.Run("advanced target", func(t *testing.T) { acceptPromotedArtifactSingle(t, true) })
}

func acceptPromotedArtifactSingle(t *testing.T, advanced bool) {
	f := newWorkspaceFixture(t)
	project := f.binding.Manifest.ProjectID
	const session = "single-integration-coordinator"
	enrollment, err := activation.SelfEnroll(f.binding.Manifest, session, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(f.binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	const ref = "refs/heads/agent-harness/single-artifact"
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base)
	input, producer := prepareIntegrationArtifactInput(t, f, "feature.txt", "independent feature")
	targetBase := f.base
	if advanced {
		peer := preserveIntegrationFixture(t, f, "prior-accepted-work", "prior.txt", "accepted prior work")
		candidate, found, err := f.db.WorkspaceCandidate(peer)
		if err != nil || !found {
			t.Fatalf("prior workspace candidate: %+v, %v", candidate, err)
		}
		targetBase = candidate.Revision
		fixtureGitRun(t, f.git, f.repo, "update-ref", ref, targetBase, f.base)
	}
	_, successor, err := f.db.AdmitTaskForMission(project, f.mission, "Document the accepted feature", "TEST", core.RoleImplementation, []string{producer.ID})
	if err != nil {
		t.Fatal(err)
	}
	grant, err := f.db.IssueCoordinatorIntegrationGrant(store.CoordinatorGrant{ProjectID: project, MissionID: f.mission, SessionID: session,
		MaxConcurrency: 2, ArtifactGitExecutable: f.git, IntegrationTarget: ref, AllowIntegrationAccept: true}, 0)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := f.binding.PrepareWorkspace(grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(workspace)
	s, err := openCoordinatorMCP(f.repo, grant.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Store.Close() })
	call := func(tool string, args map[string]any) string {
		return coordinatorArtifactMCP(t, s, "tools/call", map[string]any{"name": tool, "arguments": args})
	}
	const request = "single-preserved-workspace"
	args := map[string]any{"request_id": request, "left_workspace_id": input.ID, "target_revision": targetBase}
	args["right_workspace_id"] = input.ID
	if out := call("coordinator_integration_prepare", args); !strings.Contains(out, `"error":`) {
		t.Fatalf("accepted a duplicate as a two-workspace candidate: %s", out)
	}
	delete(args, "right_workspace_id")
	if advanced {
		tree := fixtureGitRun(t, f.git, f.repo, "rev-parse", f.base+"^{tree}")
		unrelated := fixtureGitRun(t, f.git, f.repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", tree, "-m", "Unrelated target")
		fixtureGitRun(t, f.git, f.repo, "update-ref", ref, unrelated, targetBase)
		args["target_revision"] = unrelated
		if out := call("coordinator_integration_prepare", args); !strings.Contains(out, "does not descend from the workspace base") {
			t.Fatalf("unrelated target accepted: %s", out)
		}
		fixtureGitRun(t, f.git, f.repo, "update-ref", ref, targetBase, unrelated)
		args["target_revision"] = targetBase
	}
	prepared := call("coordinator_integration_prepare", args)
	if strings.Contains(prepared, `"error":`) || strings.Contains(prepared, "right_workspace_id") || strings.Contains(prepared, "right_revision") {
		t.Fatalf("single input was not reported with exact arity: %s", prepared)
	}
	c, found, err := f.db.IntegrationRequest(project, request)
	if err != nil || !found || c.State != "READY" || c.Revision == targetBase || c.LeftWorkspace != input.ID || (c.Revision != c.LeftRevision) != advanced || c.RightWorkspace != "" {
		t.Fatalf("unexpected durable candidate: %+v, %v", c, err)
	}
	if advanced {
		if got := fixtureGitRun(t, f.git, f.repo, "rev-list", "--parents", "-n", "1", c.Revision); got != c.Revision+" "+targetBase+" "+c.LeftRevision {
			t.Fatalf("unexpected integration parents: %s", got)
		}
		if got := fixtureGitRun(t, f.git, f.repo, "show", c.Revision+":prior.txt"); got != "accepted prior work" {
			t.Fatalf("advanced target's file changed: %q", got)
		}
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", c.Ref()); got != c.Revision {
		t.Fatalf("candidate ref = %s, expected %s", got, c.Revision)
	}
	if out := call("coordinator_integration_prepare", args); out != prepared {
		t.Fatalf("exact preparation replay changed: %s", out)
	}
	accept := func() string {
		return call("coordinator_integration_accept", map[string]any{"candidate_id": c.ID, "candidate_revision": c.Revision})
	}
	cli := func(op string, extras ...string) {
		t.Helper()
		if err := runIntegration(op, append([]string{"--project-root", f.repo, "--git", f.git, "--id", c.ID,
			"--revision", c.Revision, "--confirm"}, extras...), io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	assertState := func(task core.Task, expected string) {
		t.Helper()
		if state, err := f.db.StatusForProject(task.ID, project); err != nil || state["state"] != expected {
			t.Fatalf("task %s expected %s: %+v, %v", task.ID, expected, state, err)
		}
	}
	assertState(producer, core.Verifying)
	assertState(successor, core.Pending)
	if out := accept(); !strings.Contains(out, "exact promoted candidate") {
		t.Fatalf("accepted before verification and promotion: %s", out)
	}
	verification := "fixture-independent-single-test"
	if codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX"); codex != "" {
		exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		binary, err := os.ReadFile(exe)
		if err != nil {
			t.Fatal(err)
		}
		const check = `$ErrorActionPreference='Stop'; $p=[IO.Path]::Combine($env:AGENT_HARNESS_CHECK_SNAPSHOT,'feature.txt'); if ([IO.File]::ReadAllText($p) -eq 'independent feature') { exit 0 }; exit 7`
		cli("check", "--snapshot-root", f.parent, "--confirm-snapshot-custody", "--codex", codex, "--recipe-exe", exe,
			"--recipe-exe-sha256", fmt.Sprintf("%x", sha256.Sum256(binary)), "--recipe-arg=-NoProfile", "--recipe-arg=-NonInteractive", "--recipe-arg=-Command",
			"--recipe-arg="+check, "--failure-exit-code", "7")
		record, found, err := f.db.IntegrationCheckEvidence(c)
		if err != nil || !found || record.ExitCode != 0 {
			t.Fatalf("installed native verification did not supply passing evidence: %+v, %v", record, err)
		}
		verification = record.ID
	} else {
		cli("verify", "--evidence", verification, "--pass")
	}
	assertState(successor, core.Pending)
	cli("promote", "--target", ref, "--base", targetBase, "--confirm-exclusive-git-custody")
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, targetBase, c.Revision)
	if out := accept(); !strings.Contains(out, "no longer points to the promoted revision") {
		t.Fatalf("accepted after the target moved: %s", out)
	}
	assertState(successor, core.Pending)
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, c.Revision, targetBase)
	accepted := accept()
	if strings.Contains(accepted, `"error":`) || strings.Contains(accepted, "right_evidence_id") || !strings.Contains(accepted, "left_evidence_id") || !strings.Contains(accepted, verification) {
		t.Fatalf("acceptance did not return one linked evidence ID: %s", accepted)
	}
	assertState(producer, core.Accepted)
	assertState(successor, core.Ready)
	fixtureGitRun(t, f.git, f.repo, "update-ref", ref, targetBase, c.Revision)
	if replay := accept(); replay != accepted {
		t.Fatalf("durable acceptance replay changed after subsequent branch movement: %s", replay)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD"); got != f.base {
		t.Fatal("single-artifact integration moved the primary checkout")
	}
	t.Logf("accepted one input and released %s for promoted revision %s: %s", successor.ID, c.Revision, accepted)
}

func prepareIntegrationArtifactInput(t *testing.T, f workspaceFixture, path, content string) (store.Workspace, core.Task) {
	t.Helper()
	w := f.prepare(t, "capture-"+path)
	project := f.binding.Manifest.ProjectID
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	_, task, err := f.db.AdmitCommittedArtifactTask(project, f.mission, "Capture "+path, core.RoleImplementation, path, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	worker := "fixture-" + path
	if err := f.db.EnrollSessionForProjectRole(worker, project, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueTaskDirective(task.ID, worker, project, task.Version, "claim-"+path)
	if err != nil {
		t.Fatal(err)
	}
	queue := "fixture-queue-" + path
	if err := f.db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: project, Assignment: a, OutboxID: outbox, QueueID: queue,
		Receipt: "sha256:fixture", Payload: "fixture output", Kind: "TEST", Outcome: "PASS", Digest: "sha256:" + digest}); err != nil {
		t.Fatal(err)
	}
	target, err := f.db.CommittedArtifactTarget(project, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Directory, path), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runArtifactCandidate([]string{"--project-root", f.repo, "--git", f.git, "--task", task.ID, "--workspace", w.ID,
		"--base", f.base, "--expected-version", fmt.Sprint(target.Version), "--confirm"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	return w, task
}
