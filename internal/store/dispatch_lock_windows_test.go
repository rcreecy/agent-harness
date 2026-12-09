//go:build windows

package store

import (
	"errors"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDispatchLockKeepsWindowsMutexOwnerThread(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	callbackErr := errors.New("callback sentinel")
	err := withDispatchProjectionLock(path, func() error {
		thread := windows.GetCurrentThreadId()
		for range 100 {
			runtime.Gosched()
			if windows.GetCurrentThreadId() != thread {
				t.Error("dispatch callback moved off the mutex owner thread")
				break
			}
		}
		return callbackErr
	})
	if err != callbackErr {
		t.Fatalf("dispatch did not release the mutex and preserve callback error: %v", err)
	}
	if err := withDispatchProjectionLock(path, func() error { return nil }); err != nil {
		t.Fatalf("dispatch mutex could not be reacquired: %v", err)
	}
}

func TestDispatchLockOpensExistingMutex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	// A Windows mutex permits reentry by its owner. The outer callback keeps
	// the named mutex alive so the inner call exercises ERROR_ALREADY_EXISTS.
	if err := withDispatchProjectionLock(path, func() error {
		return withDispatchProjectionLock(path, func() error { return nil })
	}); err != nil {
		t.Fatalf("existing dispatch mutex was unavailable: %v", err)
	}
}
