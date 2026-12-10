//go:build !windows

package main

import "errors"

func snapshotDirectoryIdentity(string) (string, error) {
	return "", errors.New("snapshot directory identity is available on Windows")
}

func withIntegrationGitConfig(_ committedArtifactGit, _ func() error) error {
	return errors.New("controlled integration configuration custody is available on Windows")
}

func withReadOnlyFileCustody(_ []string, _ func() error) error {
	return errors.New("integration recipe custody is available on Windows")
}
