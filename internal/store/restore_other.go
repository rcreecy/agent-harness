//go:build !windows

package store

import "os"

func publishRestoredDatabase(source, destination string) error {
	return os.Link(source, destination)
}
