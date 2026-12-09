//go:build !windows

package nativecontrol

import "os"

func makePrivateSocketDirectory(path string) error {
	return os.Mkdir(path, 0700)
}
