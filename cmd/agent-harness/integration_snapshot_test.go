package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIntegrationSnapshotUsesRawGitBytesAndRefusesProjectConfig(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("verifier snapshot targets Windows")
	}
	git, repo, base := committedArtifactTestRepository(t)
	g := committedArtifactGit{executable: git, root: repo}
	const path = "verified artifact.txt"
	if err := os.WriteFile(filepath.Join(repo, path), []byte("uncommitted checkout data\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshot := t.TempDir()
	if err := materializeIntegrationSnapshot(g, snapshot, base); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(filepath.Join(snapshot, path)); err != nil || string(content) != "committed result\n" {
		t.Fatalf("snapshot did not use the exact committed bytes: %q, %v", content, err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, path), []byte("unexpected mutation\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := confirmIntegrationSnapshot(g, snapshot, base); err == nil {
		t.Fatal("changed snapshot passed exact revision recheck")
	}
	if err := os.Mkdir(filepath.Join(repo, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".codex", "config.toml"), []byte("# inert fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, git, repo, "add", "--", ".codex/config.toml")
	fixtureGitRun(t, git, repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgSign=false", "commit", "-m", "Fixture project configuration")
	revision := fixtureGitRun(t, git, repo, "rev-parse", "HEAD")
	refused := t.TempDir()
	if err := materializeIntegrationSnapshot(g, refused, revision); err == nil || !strings.Contains(err.Error(), "portable regular Git files") {
		t.Fatalf("project-local configuration passed snapshot admission: %v", err)
	}
	if files, err := os.ReadDir(refused); err != nil || len(files) != 0 {
		t.Fatalf("rejected tree left materialized files: %v, %v", files, err)
	}
}
