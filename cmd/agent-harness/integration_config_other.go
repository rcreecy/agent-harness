//go:build !windows

package main

import "errors"

func withIntegrationGitConfig(_ committedArtifactGit, _ func() error) error {
	return errors.New("controlled integration configuration custody is available on Windows")
}

func withReadOnlyFileCustody(_ []string, _ func() error) error {
	return errors.New("integration recipe custody is available on Windows")
}
