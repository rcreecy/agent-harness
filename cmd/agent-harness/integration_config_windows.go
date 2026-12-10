package main

import (
	"errors"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Hold read-only Windows handles across inspection and merge-tree. Omitting
// write and delete sharing prevents concurrent config edits and replacement.
func withIntegrationGitConfig(g committedArtifactGit, fn func() error) error {
	dir := filepath.Join(g.root, ".git")
	return withReadOnlyFileCustody([]string{dir, filepath.Join(dir, "config")}, fn)
}

func withReadOnlyFileCustody(paths []string, fn func() error) error {
	for _, path := range paths {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return errors.New("integration could not establish read-only file custody")
		}
		defer windows.CloseHandle(handle)
	}
	return fn()
}
