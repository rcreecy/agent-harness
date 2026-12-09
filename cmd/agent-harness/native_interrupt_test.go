package main

import (
	"strings"
	"testing"
)

func TestNativeInterruptRequiresConfirmationAndBoundEndpoint(t *testing.T) {
	args := []string{"--project-root", "unused", "--session", "reviewer", "--turn", "turn",
		"--expected-version", "2", "--request-id", "request"}
	if err := runNativeInterrupt(args); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("unconfirmed interruption was not rejected: %v", err)
	}
	if err := runNativeInterrupt(append(args, "--confirm", "--socket", "unbound")); err == nil ||
		!strings.Contains(err.Error(), "flag provided but not defined: -socket") {
		t.Fatalf("interruption accepted a caller-supplied socket: %v", err)
	}
}
