package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateScopedDBPath(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "lab", "state.db")
	if _, err := validateScopedDBPath(root, inside); err == nil {
		t.Fatal("missing parent accepted")
	}
	if err := ensureTestDir(filepath.Dir(inside)); err != nil {
		t.Fatal(err)
	}
	if _, err := validateScopedDBPath(root, inside); err != nil {
		t.Fatal(err)
	}
	if _, err := validateScopedDBPath(root, filepath.Join(root, "..", "outside.db")); err == nil {
		t.Fatal("escaped path accepted")
	}
}

func ensureTestDir(path string) error { return os.MkdirAll(path, 0700) }
