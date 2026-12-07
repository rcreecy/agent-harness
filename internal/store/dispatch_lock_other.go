//go:build !windows

package store

func withDispatchProjectionLock(_ string, fn func() error) error { return fn() }
