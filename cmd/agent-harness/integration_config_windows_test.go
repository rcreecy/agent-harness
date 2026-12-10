package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIntegrationHoldsGitConfigReadOnly(t *testing.T) {
	git, repo, _ := committedArtifactTestRepository(t)
	g := committedArtifactGit{executable: git, root: repo}
	config := filepath.Join(repo, ".git", "config")
	if err := withIntegrationGitConfig(g, func() error {
		if err := checkIntegrationGitConfig(g); err != nil {
			return err
		}
		if writer, err := os.OpenFile(config, os.O_WRONLY, 0); err == nil {
			_ = writer.Close()
			t.Fatal("shared Git config could be opened for writing during merge custody")
		}
		if err := os.Rename(config, config+".moved"); err == nil {
			t.Fatal("shared Git config could be renamed during merge custody")
		}
		if err := os.Rename(filepath.Dir(config), filepath.Dir(config)+".moved"); err == nil {
			t.Fatal("shared Git directory could be renamed during merge custody")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fixtureGitRun(t, git, repo, "config", "merge.fixture.driver", "false")
	if err := withIntegrationGitConfig(g, func() error { return checkIntegrationGitConfig(g) }); err == nil {
		t.Fatal("merge configuration became executable after custody was released")
	}
}
