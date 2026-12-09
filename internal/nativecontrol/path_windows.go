//go:build windows

package nativecontrol

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func directLocalPath(path string) bool {
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(path) + "\\")
	if err != nil {
		return false
	}
	switch windows.GetDriveType(root) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_RAMDISK, windows.DRIVE_CDROM:
	default:
		return false
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	// Resolve the explicit file handle, including installed MSIX executables
	// whose parent directories deny enumeration to the interactive user.
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	var nameBuffer [maxPathBytes + 5]uint16
	length, err := windows.GetFinalPathNameByHandle(handle, &nameBuffer[0], uint32(len(nameBuffer)), 0)
	if err != nil || length == 0 || length >= uint32(len(nameBuffer)) {
		return false
	}
	resolved := strings.TrimPrefix(windows.UTF16ToString(nameBuffer[:length]), "\\\\?\\")
	return sameLocalPath(path, resolved)
}
