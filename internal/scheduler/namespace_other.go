//go:build !windows

package scheduler

import "errors"

func schedulerLocalAppData() (string, error) {
	return "", errors.New("project scheduler namespaces require Windows")
}
