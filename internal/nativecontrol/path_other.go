//go:build !windows

package nativecontrol

import (
	"errors"
	"path/filepath"
)

func SnapshotDirectoryIdentity(string) (string, error) {
	return "", errors.New("snapshot directory identity is available on Windows")
}

func RemoveEmptyDirectory(string, string, func() error) error {
	return errors.New("verified empty directory removal requires Windows")
}

func WithDirectoryIdentity(string, string, func() error) error {
	return errors.New("verified directory custody requires Windows")
}

func WithDirectoryDeliverable(string, int, bool, func([]byte, func() error) error) error {
	return errors.New("verified directory deliverable handling requires Windows")
}

func directLocalPath(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}
