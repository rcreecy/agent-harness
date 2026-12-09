package nativequeue

import (
	"context"
	"testing"
)

func TestQueueUsesFixedArgvAndVerifiesTarget(t *testing.T) {
	const target = "01a25c29-0000-7000-8000-000000000001"
	result, err := QueueWithRunner(context.Background(), `C:\codex.exe`, target, "AGENT-HARNESS v1;kind=TASK_DIRECTIVE", func(_ context.Context, path string, args []string) ([]byte, error) {
		if path != `C:\codex.exe` || len(args) != 5 || args[0] != "queue" || args[1] != "--thread" || args[2] != target || args[3] != "--message" || args[4] == "" {
			t.Fatalf("unexpected argv: %s %#v", path, args)
		}
		return []byte("Queued message msg-1 for thread " + target + "."), nil
	})
	if err != nil || result.QueuedID != "msg-1" {
		t.Fatalf("unexpected result: %+v %v", result, err)
	}
}

func TestQueueRejectsMismatchedTarget(t *testing.T) {
	_, err := QueueWithRunner(context.Background(), `C:\codex.exe`, "01a25c29-0000-7000-8000-000000000001", "message", func(context.Context, string, []string) ([]byte, error) {
		return []byte("Queued message msg-1 for thread 01a25c29-0000-7000-8000-000000000002."), nil
	})
	if err == nil {
		t.Fatal("mismatched target was accepted")
	}
}

func TestQueueRejectsThreadNameBeforeStartingCodex(t *testing.T) {
	_, err := QueueWithRunner(context.Background(), `C:\codex.exe`, "Friendly chat name", "message", func(context.Context, string, []string) ([]byte, error) {
		t.Fatal("native queue invoked with a thread name")
		return nil, nil
	})
	if err == nil {
		t.Fatal("thread name was accepted")
	}
}

func TestQueuePinsExplicitLocalSocket(t *testing.T) {
	const target = "01a25c29-0000-7000-8000-000000000001"
	const path = `C:\isolated\a.sock`
	result, err := queueWithRunner(context.Background(), `C:\codex.exe`, target, "bounded directive", path,
		func(_ context.Context, _ string, args []string) ([]byte, error) {
			if len(args) != 8 || args[5] != "--remote" || args[6] != "unix://"+path || args[7] != "--resume" {
				t.Fatalf("native queue did not select explicitly delegated socket: %v", args)
			}
			return []byte("Queued message submitted for thread " + target + ".\nResume outcome unknown."), nil
		})
	if err != nil || result.QueuedID != "submitted" {
		t.Fatalf("successful local queue submission was lost: %v, %v", result, err)
	}
}
