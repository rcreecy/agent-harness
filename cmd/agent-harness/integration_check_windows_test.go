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
	"strings"
	"testing"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/mcp"
	"agent-harness/internal/store"
)

func TestIntegrationCheckObservesInstalledMXCOnExactCombinedRevision(t *testing.T) {
	codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	if codex == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX to use installed Codex")
	}
	f := newWorkspaceFixture(t)
	const target = "refs/heads/agent-harness/verified-combined"
	fixtureGitRun(t, f.git, f.repo, "update-ref", target, f.base)
	left := preserveIntegrationFixture(t, f, "left", "a.txt", "7")
	right := preserveIntegrationFixture(t, f, "right", "b.txt", "6")
	repair := preserveIntegrationFixture(t, f, "repair", "b.txt", "3")
	bad := prepareIntegrationCheckFixture(t, f, target, "fails-combined", left, right)
	good := prepareIntegrationCheckFixture(t, f, target, "remediated", left, repair)
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(binary))
	const recipe = `$ErrorActionPreference='Stop'; $root=$env:AGENT_HARNESS_CHECK_SNAPSHOT; try { $sum=[int][IO.File]::ReadAllText([IO.Path]::Combine($root,'a.txt'))+[int][IO.File]::ReadAllText([IO.Path]::Combine($root,'b.txt')); if ($sum -gt 10) { exit 7 }; exit 0 } catch { exit 8 }`
	checkArgs := func(c store.IntegrationCandidate, hash, invocation string) []string {
		return []string{"--project-root", f.repo, "--git", f.git, "--id", c.ID, "--revision", c.Revision,
			"--snapshot-root", f.parent, "--codex", codex, "--recipe-exe", exe, "--recipe-exe-sha256", hash,
			"--recipe-arg=-NoProfile", "--recipe-arg=-NonInteractive", "--recipe-arg=-Command", "--recipe-arg=" + invocation,
			"--failure-exit-code", "7", "--confirm", "--confirm-snapshot-custody"}
	}
	withoutCustody := checkArgs(bad, digest, recipe)
	if err := runIntegration("check", withoutCustody[:len(withoutCustody)-1], io.Discard); err == nil {
		t.Fatal("verification ran without snapshot custody confirmation")
	}
	if err := runIntegration("check", checkArgs(bad, strings.Repeat("0", 64), recipe), io.Discard); err == nil || !strings.Contains(err.Error(), "approved SHA-256") {
		t.Fatalf("wrong executable digest was not refused: %v", err)
	}
	if err := runIntegration("check", checkArgs(bad, digest, `exit 8`), io.Discard); err == nil || !strings.Contains(err.Error(), "inconclusive code 8") {
		t.Fatalf("unrecognized exit was recorded as a verdict: %v", err)
	}
	if c, found, err := f.db.IntegrationCandidate(bad.ProjectID, bad.ID); err != nil || !found || c.State != "READY" || c.Evidence != "" {
		t.Fatalf("inconclusive attempts changed the candidate: %+v, %v", c, err)
	}
	injector, err := sql.Open("sqlite", f.binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	if _, err := injector.Exec(`CREATE TRIGGER fail_integration_check_reservation BEFORE INSERT ON integration_check_leases
		BEGIN SELECT RAISE(ABORT,'fixture reservation lost'); END`); err != nil {
		t.Fatal(err)
	}
	if err := runIntegration("check", checkArgs(bad, digest, recipe), io.Discard); err == nil || !strings.Contains(err.Error(), "fixture reservation lost") {
		t.Fatalf("reservation failure was not surfaced: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(f.parent, "ah-check-*")); err != nil || len(matches) != 0 {
		t.Fatalf("verification created a directory without a committed reservation: %v, %v", matches, err)
	}
	if _, err := injector.Exec(`DROP TRIGGER fail_integration_check_reservation`); err != nil {
		t.Fatal(err)
	}
	if _, err := injector.Exec(`CREATE TRIGGER fail_integration_check_evidence BEFORE INSERT ON integration_check_evidence
		BEGIN SELECT RAISE(ABORT,'fixture check rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if err := runIntegration("check", checkArgs(bad, digest, recipe), io.Discard); err == nil || !strings.Contains(err.Error(), "fixture check rollback") {
		t.Fatalf("evidence write failure was not surfaced: %v", err)
	}
	if c, found, err := f.db.IntegrationCandidate(bad.ProjectID, bad.ID); err != nil || !found || c.State != "READY" || c.Evidence != "" {
		t.Fatalf("a candidate verdict survived evidence rollback: %+v, %v", c, err)
	}
	if _, err := injector.Exec(`DROP TRIGGER fail_integration_check_evidence`); err != nil {
		t.Fatal(err)
	}
	runCheck := func(operation string, args []string, revision, state string, code int) store.IntegrationCheckEvidence {
		t.Helper()
		var out bytes.Buffer
		if err := runIntegration(operation, args, &out); err != nil {
			t.Fatal(err)
		}
		var result struct {
			State, Evidence string
			Check           store.IntegrationCheckEvidence `json:"observed_check"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.State != state ||
			result.Check.ID == "" || result.Evidence != result.Check.ID || result.Check.Revision != revision ||
			result.Check.ExitCode != code || result.Check.ExecutableSHA256 != digest {
			t.Fatalf("invalid verification readback: %s, %v", out.String(), err)
		}
		return result.Check
	}
	failed := runCheck("check", checkArgs(bad, digest, recipe), bad.Revision, "REJECTED", 7)
	passed := runCheck("check", checkArgs(good, digest, recipe), good.Revision, "VERIFIED", 0)
	status := runCheck("status", []string{"--project-root", f.repo, "--git", f.git, "--id", good.ID}, good.Revision, "VERIFIED", 0)
	if passed != status || runCheck("check", checkArgs(good, digest, recipe), good.Revision, "VERIFIED", 0) != passed {
		t.Fatal("status and exact replay failed to retain the same independent evidence")
	}
	if err := runIntegration("check", checkArgs(good, digest, `exit 0`), io.Discard); err == nil || !strings.Contains(err.Error(), "different observed") {
		t.Fatalf("a different recipe altered the existing evidence: %v", err)
	}
	if matches, err := filepath.Glob(filepath.Join(f.parent, "ah-check-*")); err != nil || len(matches) != 0 {
		t.Fatalf("verification left disposable resources behind: %v, %v", matches, err)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", target); got != f.base || fixtureGitRun(t, f.git, f.repo, "rev-parse", "HEAD") != f.base {
		t.Fatal("check changed the target or primary checkout")
	}
	t.Logf("combined revision %s rejected by evidence %s; remediated revision %s passed with evidence %s and recipe %s", bad.Revision, failed.ID, good.Revision, passed.ID, passed.RecipeSHA256)
}

func prepareIntegrationCheckFixture(t *testing.T, f workspaceFixture, target, request string, a, b store.Workspace) store.IntegrationCandidate {
	t.Helper()
	var out bytes.Buffer
	args := []string{"--project-root", f.repo, "--git", f.git, "--mission", f.mission, "--request-id", request,
		"--left", a.ID, "--right", b.ID, "--target", target, "--base", f.base, "--confirm"}
	if err := runIntegration("prepare", args, &out); err != nil {
		t.Fatal(err)
	}
	var candidate store.IntegrationCandidate
	if err := json.Unmarshal(out.Bytes(), &candidate); err != nil || candidate.State != "READY" {
		t.Fatalf("could not prepare check candidate: %s, %v", out.String(), err)
	}
	return candidate
}

func TestCoordinatorRunsPinnedIntegrationCheckThroughMCP(t *testing.T) {
	codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	if codex == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX to use installed Codex")
	}
	f := newWorkspaceFixture(t)
	const session = "fixture-integration-check-coordinator"
	enrollment, err := activation.SelfEnroll(f.binding.Manifest, session, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := activation.Approve(f.binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	const target = "refs/heads/agent-harness/delegated-verification"
	const otherTarget = "refs/heads/agent-harness/other-verification"
	for _, ref := range []string{target, otherTarget} {
		fixtureGitRun(t, f.git, f.repo, "update-ref", ref, f.base)
	}
	left := preserveIntegrationFixture(t, f, "left", "left.txt", "left")
	right := preserveIntegrationFixture(t, f, "right", "right.txt", "right")
	candidate := prepareIntegrationCheckFixture(t, f, target, "delegated-check", left, right)
	other := prepareIntegrationCheckFixture(t, f, otherTarget, "another-target", left, right)
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	const script = `$ErrorActionPreference='Stop'; $root=$env:AGENT_HARNESS_CHECK_SNAPSHOT; if (([IO.File]::ReadAllText([IO.Path]::Combine($root,'left.txt')).Trim() -eq 'left') -and ([IO.File]::ReadAllText([IO.Path]::Combine($root,'right.txt')).Trim() -eq 'right')) { exit 0 }; exit 7`
	file, err := os.Open(codex)
	if err != nil {
		t.Fatal(err)
	}
	sha := sha256.New()
	if _, err := io.Copy(sha, file); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	codexDigest := fmt.Sprintf("%x", sha.Sum(nil))
	config, err := json.Marshal(delegatedIntegrationRecipe{Codex: codex, CodexSHA256: codexDigest, Executable: exe, ExecutableSHA256: fmt.Sprintf("%x", sha256.Sum256(binary)),
		Args: []string{"-NoProfile", "-NonInteractive", "-Command", script}, TimeoutMs: 15000, FailureExitCode: 7, SnapshotRoot: f.parent})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "verification.json")
	writeRecipe := func(data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeRecipe(config)
	originalArgs := os.Args
	t.Cleanup(func() { os.Args = originalArgs })
	enable := func(version int, options ...string) error {
		os.Args = append([]string{"agent-harness", "coordinator", "enable", "--project-root", f.repo, "--mission", f.mission,
			"--expected-version", fmt.Sprint(version), "--max-concurrency", "2", "--artifact-git", f.git, "--integration-target", target, "--confirm"}, options...)
		return runCoordinator()
	}
	open := func(version int) *mcp.Server {
		t.Helper()
		t.Chdir(f.binding.Workspace(version))
		s, err := openCoordinatorMCP(f.repo, version)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Store.Close() })
		return s
	}
	if err := enable(0, "--integration-recipe", path); err == nil {
		t.Fatal("recipe authority was issued without snapshot custody")
	}
	if err := enable(0); err != nil {
		t.Fatal(err)
	}
	unscoped := open(1)
	const tool = "coordinator_integration_check"
	call := func(s *mcp.Server, name string, args map[string]any) string {
		t.Helper()
		return coordinatorArtifactMCP(t, s, "tools/call", map[string]any{"name": name, "arguments": args})
	}
	args := map[string]any{"candidate_id": candidate.ID, "candidate_revision": candidate.Revision}
	requireError := func(s *mcp.Server, detail string) {
		t.Helper()
		if reply := call(s, tool, args); !strings.Contains(reply, `"error":`) || !strings.Contains(reply, detail) {
			t.Fatalf("expected %q: %s", detail, reply)
		}
	}
	if out := coordinatorArtifactMCP(t, unscoped, "tools/list", nil); strings.Contains(out, tool) {
		t.Fatal("preparation grant advertised verification execution")
	}
	requireError(unscoped, "unavailable")
	options := []string{"--integration-recipe", path, "--confirm-integration-snapshot-custody"}
	writeRecipe(bytes.Replace(config, []byte(codexDigest), []byte(strings.Repeat("0", 64)), 1))
	if err := enable(1, options...); err == nil || !strings.Contains(err.Error(), "approved Codex runtime check") {
		t.Fatalf("a different Codex binary digest could be delegated: %v", err)
	}
	writeRecipe(append([]byte(`{"Codex":"ignored",`), config[1:]...))
	if err := enable(1, options...); err == nil || !strings.Contains(err.Error(), "invalid or duplicate field names") {
		t.Fatalf("an aliased JSON key could be delegated: %v", err)
	}
	writeRecipe(config)
	if err := enable(1, options...); err != nil {
		t.Fatal(err)
	}
	s := open(2)
	pin := fmt.Sprintf("%x", sha256.Sum256(config))
	if out := coordinatorArtifactMCP(t, s, "tools/list", nil); !strings.Contains(out, tool) {
		t.Fatalf("explicit recipe grant did not advertise verification: %s", out)
	}
	if out := call(s, "coordinator_context", map[string]any{}); !strings.Contains(out, pin) || strings.Contains(out, "verification.json") {
		t.Fatalf("recipe discovery omitted its digest or disclosed its path: %s", out)
	}
	args["args"] = []string{"exit 0"}
	requireError(s, "requires the candidate ID and revision")
	delete(args, "args")
	args["candidate_id"], args["candidate_revision"] = other.ID, other.Revision
	requireError(s, "outside the current integration check grant")
	args["candidate_id"], args["candidate_revision"] = candidate.ID, candidate.LeftRevision
	requireError(s, "outside the current integration check grant")
	args["candidate_revision"] = candidate.Revision
	writeRecipe(append(append([]byte(nil), config...), '\n'))
	requireError(s, "approved integration recipe is unavailable or has changed")
	writeRecipe(config)
	blockedAt, err := os.MkdirTemp(f.parent, "ah-check-")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveIntegrationCheckExecution(candidate, pin, blockedAt, s.Coordinator); err != nil {
		t.Fatal(err)
	}
	requireError(s, "prior integration check requires runtime and snapshot reconciliation")
	manualCheck := []string{"--project-root", f.repo, "--git", f.git, "--id", candidate.ID, "--revision", candidate.Revision,
		"--pass", "--evidence", "fixture-attestation", "--confirm"}
	if err := runIntegration("verify", manualCheck, io.Discard); err == nil || !strings.Contains(err.Error(), "still requires reconciliation") {
		t.Fatalf("manual verification overtook the unresolved execution: %v", err)
	}
	reconcile := []string{"--project-root", f.repo, "--id", candidate.ID, "--revision", candidate.Revision, "--confirm", "--confirm-check-quiescence"}
	if err := runIntegration("reconcile-check", reconcile, io.Discard); err == nil || !strings.Contains(err.Error(), "snapshot still exists") {
		t.Fatalf("reconciliation accepted an existing snapshot: %v", err)
	}
	if err := os.Remove(blockedAt); err != nil {
		t.Fatal(err)
	}
	if err := runIntegration("reconcile-check", reconcile, io.Discard); err != nil {
		t.Fatal(err)
	}
	if out := call(s, tool, args); strings.Contains(out, `"error":`) || !strings.Contains(out, "VERIFIED") || !strings.Contains(out, pin) {
		t.Fatalf("approved recipe did not verify the exact candidate: %s", out)
	}
	check, found, err := f.db.IntegrationCheckEvidence(candidate)
	if err != nil || !found || check.ExitCode != 0 || check.Revision != candidate.Revision || check.RecipeSHA256 != pin {
		t.Fatalf("missing independent evidence: %+v, %v", check, err)
	}
	if err := enable(2, options...); err != nil {
		t.Fatal(err)
	}
	requireError(s, "stale")
	replacement := open(3)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if out := call(replacement, tool, args); strings.Contains(out, `"error":`) || !strings.Contains(out, check.ID) {
		t.Fatalf("replacement could not recover the exact recorded check: %s", out)
	}
	// Replace the grant again without recipe execution authority and leave
	// the recipe unavailable. Historical inventory only needs mission read access.
	if err := enable(3); err != nil {
		t.Fatal(err)
	}
	const inventory = "coordinator_integration_candidates"
	if out := call(replacement, inventory, nil); !strings.Contains(out, `"error":`) || !strings.Contains(out, "stale") {
		t.Fatalf("displaced workspace could still read integration evidence: %s", out)
	}
	reader := open(4)
	if out := coordinatorArtifactMCP(t, reader, "tools/list", nil); strings.Contains(out, tool) {
		t.Fatal("history reader received execution authority")
	}
	if out := call(reader, inventory, nil); strings.Contains(out, `"error":`) || !strings.Contains(out, "observed_check") ||
		!strings.Contains(out, check.ID) || !strings.Contains(out, check.ExecutableSHA256) || !strings.Contains(out, "UNOBSERVED") {
		t.Fatalf("replacement could not recover independent evidence through inventory: %s", out)
	}
	if got := fixtureGitRun(t, f.git, f.repo, "rev-parse", target); got != f.base {
		t.Fatal("delegated verification advanced the target")
	}
	if matches, err := filepath.Glob(filepath.Join(f.parent, "ah-check-*")); err != nil || len(matches) != 0 {
		t.Fatalf("delegated verification left disposable resources behind: %v, %v", matches, err)
	}
	t.Logf("coordinator grant 2 verified %s with receipt %s under pinned recipe %s; grant 3 recovered the same receipt", candidate.Revision, check.ID, pin)
}
