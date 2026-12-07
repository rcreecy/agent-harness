//go:build windows

package store

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"golang.org/x/sys/windows"
)

func withDispatchProjectionLock(path string, fn func() error) error {
	digest := sha256.Sum256([]byte(path))
	name := "Local\\AgentHarness-Dispatch-" + hex.EncodeToString(digest[:])
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	h, err := windows.CreateMutex(nil, false, namePtr)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	result, err := windows.WaitForSingleObject(h, uint32((30 * time.Second).Milliseconds()))
	if err != nil {
		return err
	}
	if result != windows.WAIT_OBJECT_0 && result != windows.WAIT_ABANDONED {
		return errors.New("dispatch transition lock timed out")
	}
	defer windows.ReleaseMutex(h)
	return fn()
}
