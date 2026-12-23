package store

import "golang.org/x/sys/windows"

// MoveFile publishes the finalized database on the same volume and rejects an
// existing destination. The caller stages the file beside its destination.
func publishRestoredDatabase(source, destination string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}
