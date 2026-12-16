//go:build windows

package nativecontrol

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// WithDirectoryDeliverable opens only the fixed leaf under already verified
// directory custody. The handle excludes writers, replacements and aliases.
func WithDirectoryDeliverable(path string, limit int, allowRemove bool, operation func([]byte, func() error) error) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	access := uint32(windows.GENERIC_READ)
	if allowRemove {
		access |= windows.DELETE
	}
	handle, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(handle), path)
	defer file.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY|windows.FILE_ATTRIBUTE_DEVICE) != 0 ||
		info.NumberOfLinks != 1 || info.FileSizeHigh != 0 || info.FileSizeLow == 0 || uint64(info.FileSizeLow) > uint64(limit) {
		return errors.New("artifact deliverable requires one bounded direct regular file")
	}
	if !directLocalPath(path) {
		return errors.New("artifact deliverable path is indirect")
	}
	body, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil || len(body) != int(info.FileSizeLow) {
		return errors.New("artifact deliverable could not be read exactly")
	}
	if !allowRemove {
		return operation(body, nil)
	}
	return operation(body, func() error {
		remove := byte(1)
		return windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &remove, 1)
	})
}

func SnapshotDirectoryIdentity(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(handle)
	return localDirectoryIdentity(handle)
}

func localDirectoryIdentity(handle windows.Handle) (string, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return "", err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		info.FileIndexHigh == 0 && info.FileIndexLow == 0 {
		return "", errors.New("snapshot requires an identifiable direct Windows directory")
	}
	return fmt.Sprintf("%08x-%08x-%08x-%08x-%08x", info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow,
		info.CreationTime.HighDateTime, info.CreationTime.LowDateTime), nil
}

// Keep the pool and workspace directory identities stable during native
// operations that resolve their working directory by path.
func WithDirectoryIdentity(path, expected string, operation func() error) error {
	for _, dir := range []string{filepath.Dir(path), path} {
		name, err := windows.UTF16PtrFromString(dir)
		if err != nil {
			return err
		}
		// An attributes-only handle does not enforce the share mode. Opening
		// for directory listing makes the kernel enforce the delete exclusion.
		handle, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		defer windows.CloseHandle(handle)
		identity, err := localDirectoryIdentity(handle)
		if err != nil || (dir == path && identity != expected) {
			return errors.New("native workspace directory identity changed")
		}
	}
	return operation()
}

// Remove an exact empty directory through its verified handle. The kernel
// checks emptiness at disposition and the open excludes other delete handles.
func RemoveEmptyDirectory(path, expectedIdentity string, inspect func() error) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES|windows.DELETE, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	identity, err := localDirectoryIdentity(handle)
	if err != nil || identity != expectedIdentity {
		return errors.New("empty directory removal requires its exact recorded identity")
	}
	if err := inspect(); err != nil {
		return err
	}
	remove := byte(1)
	return windows.SetFileInformationByHandle(handle, windows.FileDispositionInfo, &remove, 1)
}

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
