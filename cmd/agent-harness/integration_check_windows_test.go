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
