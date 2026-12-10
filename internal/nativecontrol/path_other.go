//go:build !windows

package nativecontrol

import (
	"errors"
	"path/filepath"
)

func SnapshotDirectoryIdentity(string) (string, error) {
	return "", errors.New("snapshot directory identity is available on Windows")
}

func directLocalPath(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}
