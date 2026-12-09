package nativequeue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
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
	if err == nil || NotStarted(err) {
		t.Fatalf("mismatched receipt must leave the native effect unknown: %v", err)
	}
}

func TestQueueRejectsThreadNameBeforeStartingCodex(t *testing.T) {
	_, err := QueueWithRunner(context.Background(), `C:\codex.exe`, "Friendly chat name", "message", func(context.Context, string, []string) ([]byte, error) {
		t.Fatal("native queue invoked with a thread name")
		return nil, nil
	})
	if !NotStarted(err) {
		t.Fatalf("rejection before invoking the runner must be classified as not started: %v", err)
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

func TestQueueClassifiesLocalLaunchFailure(t *testing.T) {
	const target = "01a25c29-0000-7000-8000-000000000001"
	missing := filepath.Join(t.TempDir(), "missing-codex.exe")
	result, err := Queue(context.Background(), missing, target, "bounded directive")
	if !NotStarted(err) || result.QueuedID != "" || !NotStarted(fmt.Errorf("queue attempt: %w", err)) {
		t.Fatalf("missing executable yielded no definitive launch failure: %+v, %v", result, err)
	}
	_, injected := QueueWithRunner(context.Background(), missing, target, "bounded directive", func(context.Context, string, []string) ([]byte, error) {
		return nil, errors.New(err.Error())
	})
	if injected == nil || NotStarted(injected) {
		t.Fatalf("runner text established absence of a native effect: %v", injected)
	}
}

func TestQueueWaitFailureLeavesEffectUnknown(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = runQueueCommand(ctx, executable, []string{"-test.agent-harness-invalid-flag"})
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || NotStarted(err) {
		t.Fatalf("child exit after launch must leave the native effect unknown: %v", err)
	}
}

func TestQueueRejectsMalformedAcknowledgementWithUnknownEffect(t *testing.T) {
	const target = "01a25c29-0000-7000-8000-000000000001"
	result, err := QueueWithRunner(context.Background(), "fixture", target, "bounded directive", func(context.Context, string, []string) ([]byte, error) {
		return []byte("Queue operation returned without a receipt."), nil
	})
	if result.QueuedID != "" || err == nil || NotStarted(err) {
		t.Fatalf("malformed receipt must leave the native effect unknown: %+v, %v", result, err)
	}
}
