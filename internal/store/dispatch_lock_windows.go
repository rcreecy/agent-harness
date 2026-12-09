//go:build windows

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

func withDispatchProjectionLock(path string, fn func() error) (err error) {
	digest := sha256.Sum256([]byte(path))
	name := "Local\\AgentHarness-Dispatch-" + hex.EncodeToString(digest[:])
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	h, err := windows.CreateMutex(nil, false, namePtr)
	// CreateMutex returns a usable handle with ERROR_ALREADY_EXISTS when a
	// competing operation already opened the named mutex.
	if err != nil && (h == 0 || !errors.Is(err, windows.ERROR_ALREADY_EXISTS)) {
		return err
	}
	defer windows.CloseHandle(h)
	// Windows mutex ownership follows the OS thread. Keep the callback and
	// release on the thread that acquires the mutex, even when it blocks.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	result, err := windows.WaitForSingleObject(h, uint32((30 * time.Second).Milliseconds()))
	if err != nil {
		return err
	}
	if result != windows.WAIT_OBJECT_0 && result != windows.WAIT_ABANDONED {
		return errors.New("dispatch transition lock timed out")
	}
	defer func() {
		if releaseErr := windows.ReleaseMutex(h); releaseErr != nil {
			err = errors.Join(err, releaseErr)
		}
	}()
	return fn()
}
