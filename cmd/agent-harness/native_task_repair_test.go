package main

import (
	"strings"
	"testing"
)

func TestManagedRepairArchiveRefusesExplicitEmptyAbandonment(t *testing.T) {
	err := runManagedRepairArchive([]string{"--project-root", t.TempDir(), "--outbox", "outbox", "--turn", "turn",
		"--confirm-exclusive-runtime-custody", "--abandon-after-runtime-restart="})
	if err == nil || !strings.Contains(err.Error(), "exact nonempty attempt ID") {
		t.Fatalf("empty abandonment fell through to archive: %v", err)
	}
}
