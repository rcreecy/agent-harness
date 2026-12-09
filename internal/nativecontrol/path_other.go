//go:build !windows

package nativecontrol

import "path/filepath"

func directLocalPath(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == path
}
