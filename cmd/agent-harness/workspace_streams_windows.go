package main

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	streamLibrary = windows.NewLazySystemDLL("kernel32.dll")
	firstStream   = streamLibrary.NewProc("FindFirstStreamW")
	nextStream    = streamLibrary.NewProc("FindNextStreamW")
)

func hasNamedWorkspaceStream(path string) (bool, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	var data struct {
		Size int64
		Name [296]uint16
	}
	handle, _, err := firstStream.Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&data)), 0)
	if windows.Handle(handle) == windows.InvalidHandle {
		if errors.Is(err, windows.ERROR_HANDLE_EOF) || errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
			return false, nil
		}
		return false, err
	}
	defer windows.FindClose(windows.Handle(handle))
	if windows.UTF16ToString(data.Name[:]) != "::$DATA" {
		return true, nil
	}
	ok, _, err := nextStream.Call(handle, uintptr(unsafe.Pointer(&data)))
	if ok == 0 && !errors.Is(err, windows.ERROR_HANDLE_EOF) {
		return false, err
	}
	return ok != 0, nil
}
