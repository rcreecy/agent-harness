//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

const openEndedFixtureTarget = "refs/heads/agent-harness/open-ended-fixture"

func openEndedFixtureRecipe(t *testing.T, codex string, manifest Manifest) []string {
	t.Helper()
	digest := func(path string) string {
		t.Helper()
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		hash := sha256.New()
		if _, err := io.Copy(hash, f); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", hash.Sum(nil))
	}
	exe := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	parent := filepath.Join(filepath.Dir(manifest.ProjectRoot), "ck")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	const script = "$ErrorActionPreference='Stop'; $dir=$env:AGENT_HARNESS_CHECK_SNAPSHOT; $source=[IO.File]::ReadAllText([IO.Path]::Combine($dir,'calculator.go')); if ($source.Contains('return a + b') -and [IO.File]::Exists([IO.Path]::Combine($dir,'calculator_test.go'))) { exit 0 }; exit 7"
	data := store.Marshal(map[string]any{
		"codex": codex, "codex_sha256": digest(codex), "executable": exe, "executable_sha256": digest(exe),
		"args": []string{"-NoProfile", "-NonInteractive", "-Command", script}, "timeout_ms": 15000,
		"failure_exit_code": 7, "snapshot_root": parent,
	})
	// Use the private lab parent. Recipe custody stays outside the repository.
	path := filepath.Join(filepath.Dir(manifest.ProjectRoot), "recipe.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return []string{"--integration-target", openEndedFixtureTarget, "--allow-integration-acceptance",
		"--integration-recipe", path, "--confirm-integration-snapshot-custody"}
}

func checkOpenEndedFixtureIntegration(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, capture store.WorkspaceArtifactCapture,
) {
	t.Helper()
	harness, root := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), binding.Manifest.ProjectRoot
	git := func(args ...string) string {
		t.Helper()
		result, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, append([]string{"-C", root}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("disposable Git operation %v: %v\n%s", args, err, result)
		}
		return strings.TrimSpace(string(result))
	}
	base := grant.WorkspacePrepareBase
	tree := git("rev-parse", base+"^{tree}")
	advance := func(parent, message string) string {
		return git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false",
			"commit-tree", tree, "-p", parent, "-m", message)
	}
	target := advance(base, "Independent fixture target advance")
	git("update-ref", openEndedFixtureTarget, target)

	prepare := func(request, target string) store.IntegrationCandidate {
		t.Helper()
		var prepared struct{ Candidate store.IntegrationCandidate }
		if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
			"request_id": request, "left_workspace_id": capture.WorkspaceID, "target_revision": target,
		}, &prepared); err != nil || prepared.Candidate.State != "READY" || prepared.Candidate.Revision == capture.Revision {
			t.Fatalf("prepare a distinct combined revision: %+v, %v", prepared, err)
		}
		return prepared.Candidate
	}
	check := func(c store.IntegrationCandidate, revision string) error {
		var result map[string]any
		return callProductiveCoordinator(ctx, control, "coordinator_integration_check", map[string]string{
			"candidate_id": c.ID, "candidate_revision": revision,
		}, &result)
	}
	promote := func(c store.IntegrationCandidate, checks ...string) ([]byte, error) {
		args := []string{"integration", "promote", "--project-root", root, "--git", grant.ArtifactGitExecutable,
			"--id", c.ID, "--target", c.TargetRef, "--base", c.TargetRevision, "--revision", c.Revision,
			"--confirm-exclusive-git-custody", "--confirm"}
		return exec.CommandContext(ctx, harness, append(args, checks...)...).CombinedOutput()
	}
	first := prepare("open-ended-drift", target)
	if err := check(first, capture.Revision); err == nil {
		t.Fatal("combined verification accepted the source revision")
	}
	if err := check(first, first.Revision); err != nil {
		t.Fatal(err)
	}
	newTarget := advance(target, "Advance the target after check")
	git("update-ref", openEndedFixtureTarget, newTarget, target)
	if output, err := promote(first, "--passed-git-check", "integer-sum"); err != nil || !strings.Contains(string(output), "STALE") {
		t.Fatalf("promotion without exact target failed to preserve stale disposition: %v\n%s", err, output)
	}
	if actual := git("rev-parse", openEndedFixtureTarget); actual != newTarget {
		t.Fatalf("stale promotion moved the target to %s", actual)
	}
	c := prepare("open-ended-combined", newTarget)
	if c.Revision == first.Revision {
		t.Fatal("new target reused a verified revision")
	}
	if err := check(c, c.Revision); err != nil {
		t.Fatal(err)
	}
	source, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "show", c.Revision+":calculator.go").Output()
	if err != nil {
		t.Fatal(err)
	}
	checkOpenEndedCalculator(t, ctx, source)

	if output, err := promote(c); err == nil {
		t.Fatalf("generic promotion bypassed protected open-ended verification: %s", output)
	}
	if output, err := promote(c, "--passed-git-check", "wrong-check"); err == nil {
		t.Fatalf("promotion accepted a different behavioral check: %s", output)
	}
	if output, err := promote(c, "--passed-git-check", "integer-sum"); err != nil {
		t.Fatalf("protected promotion: %v\n%s", err, output)
	}
	var direct map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
		"task_id": capture.TaskID, "expected_version": capture.TaskVersion, "revision": capture.Revision,
	}, &direct); err == nil {
		t.Fatal("direct acceptance consumed the original handoff after protected promotion")
	}
	accept := func() (store.IntegrationAcceptance, error) {
		var result store.IntegrationAcceptance
		err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", map[string]string{
			"candidate_id": c.ID, "candidate_revision": c.Revision,
		}, &result)
		return result, err
	}
	for _, ref := range []string{capture.Ref, c.Ref(), c.TargetRef} {
		pinned := git("rev-parse", ref)
		git("update-ref", ref, newTarget, pinned)
		if result, err := accept(); err == nil {
			t.Fatalf("accepted combined content after %s drifted: %+v", ref, result)
		}
		git("update-ref", ref, pinned, newTarget)
	}
	firstAcceptance, err := accept()
	if err != nil || firstAcceptance.Revision != c.Revision || firstAcceptance.LeftEvidence == "" {
		t.Fatalf("accept exact combined revision: %+v, %v", firstAcceptance, err)
	}
	if replay, err := accept(); err != nil || replay != firstAcceptance {
		t.Fatalf("integration replay changed the recorded evidence: %+v, %v", replay, err)
	}

	_, linked, err := db.CoordinatorIntegrationAcceptance(grant, c.ID, c.Revision)
	if err != nil || linked != firstAcceptance {
		t.Fatalf("read back durable combined acceptance: %+v, %v", linked, err)
	}
	t.Log("Anonymous writer and reviewer fixture reached protected combined promotion, integration acceptance and exact replay after target drift required fresh verification.")
}
