package scheduler

import "golang.org/x/sys/windows"

func schedulerLocalAppData() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_LocalAppData, 0)
}
