package nativequeue

import (
	"context"
	"testing"
)

func TestQueueUsesFixedArgvAndVerifiesTarget(t *testing.T) {
	result, err := QueueWithRunner(context.Background(), `C:\codex.exe`, "session", "AGENT-HARNESS v1;kind=TASK_DIRECTIVE", func(_ context.Context, path string, args []string) ([]byte, error) {
		if path != `C:\codex.exe` || len(args) != 5 || args[0] != "queue" || args[1] != "--thread" || args[2] != "session" || args[3] != "--message" || args[4] == "" {
			t.Fatalf("unexpected argv: %s %#v", path, args)
		}
		return []byte("Queued message msg-1 for thread session."), nil
	})
	if err != nil || result.QueuedID != "msg-1" {
		t.Fatalf("unexpected result: %+v %v", result, err)
	}
}

func TestQueueRejectsMismatchedTarget(t *testing.T) {
	_, err := QueueWithRunner(context.Background(), `C:\codex.exe`, "session", "message", func(context.Context, string, []string) ([]byte, error) {
		return []byte("Queued message msg-1 for thread other."), nil
	})
	if err == nil {
		t.Fatal("mismatched target was accepted")
	}
}
