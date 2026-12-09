package main

import (
	"os"
	"strings"
	"testing"
)

func TestPauseGoalRequiresExplicitConfirmationAndRejectsSocketOverride(t *testing.T) {
	previous := os.Args
	t.Cleanup(func() { os.Args = previous })
	base := []string{"agent-harness", "session", "pause-goal", "--project-root", "unused", "--session",
		"12345678-abcd-7abc-8abc-123456789abc", "--expected-version", "1", "--request-id", "pause-attempt"}
	os.Args = base
	if err := runPauseGoal(); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("missing confirmation returned %v", err)
	}
	os.Args = append(base, "--confirm", "--socket", "unused.sock")
	if err := runPauseGoal(); err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -socket") {
		t.Fatalf("explicit socket override returned %v", err)
	}
}

func TestGoalReconciliationRequiresExactConfirmedRequest(t *testing.T) {
	previous := os.Args
	t.Cleanup(func() { os.Args = previous })
	base := []string{"agent-harness", "session", "reconcile-goal", "--project-root", "unused", "--mission", "mission",
		"--session", "12345678-abcd-7abc-8abc-123456789abc", "--request-id", "pause-attempt", "--reason", "verified readback"}
	os.Args = base
	if err := runGoalReconciliation(); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("missing confirmation returned %v", err)
	}
	os.Args = append(base[:len(base)-2], "--confirm")
	if err := runGoalReconciliation(); err == nil || !strings.Contains(err.Error(), "--reason") {
		t.Fatalf("missing disposition returned %v", err)
	}
}
