//go:build !windows

package main

import "errors"

func hasNamedWorkspaceStream(string) (bool, error) {
	return false, errors.New("managed worktree cleanup requires Windows")
}
