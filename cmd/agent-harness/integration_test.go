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

	"agent-harness/internal/mcp"
	"agent-harness/internal/store"
)

func TestIntegrationVerifiesCombinedRevisionAndRetainsRejectedWork(t *testing.T) {
	f := newWorkspaceFixture(t)
	const target = "refs/heads/agent-harness/fixture-integration"
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base)
	makeCandidate := func(request, name, value string) store.Workspace {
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
	left := makeCandidate("increase-a", "a.txt", "7")
	right := makeCandidate("increase-b", "b.txt", "6")
	remediation := makeCandidate("limit-b", "b.txt", "3")
	conflict := makeCandidate("conflict-a", "a.txt", "2")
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
