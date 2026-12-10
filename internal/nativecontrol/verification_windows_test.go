package nativecontrol

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifyReadOnlyWithInstalledMXC(t *testing.T) {
	codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	if codex == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX to run the anonymous verifier probe")
	}
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	for _, trial := range []struct {
		name, command string
		code          int
	}{{"known exit", "exit 7", 7}, {"denied write", `echo unexpected>"%AGENT_HARNESS_CHECK_SNAPSHOT%\read-only-fixture.txt"`, 1}} {
		t.Run(trial.name, func(t *testing.T) {
			root := t.TempDir()
			snapshot := filepath.Join(root, "snapshot")
			if err := os.Mkdir(snapshot, 0700); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(snapshot, "read-only-fixture.txt")
			code, err := VerifyReadOnly(context.Background(), codex, root, snapshot, []string{cmd, "/d", "/c", trial.command}, 4*time.Second)
			if err != nil || code != trial.code {
				t.Fatalf("expected MXC exit %d, got %d: %v", trial.code, code, err)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("read-only command changed its snapshot: %v", err)
			}
		})
	}
	t.Run("deadline", func(t *testing.T) {
		powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		root := t.TempDir()
		snapshot := filepath.Join(root, "snapshot")
		if err := os.Mkdir(snapshot, 0700); err != nil {
			t.Fatal(err)
		}
		_, err := VerifyReadOnly(context.Background(), codex, root, snapshot, []string{powershell, "-NoProfile", "-NonInteractive", "-Command", "Start-Sleep -Seconds 5"}, time.Second)
		if err == nil || !strings.Contains(err.Error(), "deadline") {
			t.Fatalf("native timeout was not classified as inconclusive: %v", err)
		}
	})
}
