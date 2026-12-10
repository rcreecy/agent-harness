//go:build !windows

package main

import (
	"agent-harness/internal/activation"
	"agent-harness/internal/store"
	"errors"
)

func observeCoordinatorWorkspaceStorage(*store.Store, activation.CoordinatorBinding, store.CoordinatorGrant) (any, error) {
	return nil, errors.New("managed workspace storage observation requires Windows")
}
