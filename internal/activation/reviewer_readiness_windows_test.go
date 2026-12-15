//go:build windows

package activation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/nativecontrol"
	"golang.org/x/sys/windows"
)

func waitForReviewerOperator(t *testing.T, ctx context.Context, terminal windows.Handle, readyFile, reviewer string) {
	t.Helper()
	poll := time.NewTicker(125 * time.Millisecond)
	defer poll.Stop()
	deadline := time.NewTimer(120 * time.Second)
	defer deadline.Stop()
	for {
		if state, err := windows.WaitForSingleObject(terminal, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
			var exit uint32
			_ = windows.GetExitCodeProcess(terminal, &exit)
			t.Fatalf("native reviewer exited before operator readiness (code %d)", exit)
		}
		if data, err := os.ReadFile(readyFile); err == nil {
			if string(data) != reviewer {
				t.Fatal("operator readiness did not identify the exact reviewer")
			}
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal("cannot read operator readiness")
		}
		select {
		case <-ctx.Done():
			t.Fatal("native trial expired before operator readiness")
		case <-deadline.C:
			t.Fatal("native trial timed out before operator readiness")
		case <-poll.C:
		}
	}
}

func verifyPausedEmptyReviewer(ctx context.Context, observer *productiveTaskObserver, socket, workspace, reviewer string) error {
	var latest struct{ Data []json.RawMessage }
	if err := observer.call(ctx, "thread/turns/list", map[string]any{
		"threadId": reviewer, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded",
	}, &latest); err != nil || latest.Data == nil || len(latest.Data) != 0 {
		return errors.New("native trial could not confirm an empty reviewer turn history")
	}
	inspection, err := nativecontrol.Inspect(ctx, socket, workspace, reviewer)
	if err != nil || inspection.State != nativecontrol.Observed || inspection.Thread == nil || inspection.Thread.Status != "idle" ||
		inspection.Goal == nil || inspection.Goal.Status != "paused" || inspection.Goal.TokensUsed != 0 {
		return errors.New("native trial could not confirm the paused no-usage reviewer")
	}
	return nil
}

func probeDirectReviewerTerminal(t *testing.T, ctx context.Context, codex, socket, workspace, profile, appData, lab, reviewer string) {
	t.Helper()
	process, closeTerminal := openDirectReviewerTerminal(t, ctx, codex, socket, workspace, profile, appData, lab, reviewer, false)
	defer closeTerminal()
	exitPath := filepath.Join(lab, "terminal-exit")
	window := time.NewTimer(47 * time.Second)
	defer window.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-window.C:
			t.Fatal("disposable terminal did not record its bounded exit")
		case <-ctx.Done():
			t.Fatal("native readiness observation expired")
		case <-poll.C:
			if raw, err := os.ReadFile(exitPath); err == nil && len(raw) < 16 {
				code, err := strconv.Atoi(strings.TrimSpace(string(raw)))
				if err != nil || (code != 0 && code != 124) {
					t.Fatalf("the native client did not return a readiness exit: %d, %v", code, err)
				}
				if state, err := windows.WaitForSingleObject(process, 0); err != nil || state != windows.WAIT_OBJECT_0 {
					t.Fatal("native process has no confirmed exit")
				}
				t.Logf("native readiness terminal recorded exit %d", code)
				return
			}
		}
	}
}

func openDirectReviewerTerminal(t *testing.T, ctx context.Context, codex, socket, workspace, profile, appData, lab, reviewer string, productive bool) (windows.Handle, func()) {
	t.Helper()
	limit := "43000"
	message := "Opening the disposable reviewer for readiness only. Please do not send a message."
	if productive {
		limit = "175000"
		message = "Choose Leave paused, then confirm readiness in the main chat. Please leave the reviewer input empty."
	}
	return openDirectWorkerTerminal(t, ctx, codex, socket, workspace, profile, appData, lab, reviewer, limit, "Agent Harness native readiness", message)
}

const directWorkerTerminalScript = `param([string]$Codex,[string]$Socket,[string]$Workspace,[string]$Profile,[string]$AppData,[string]$Lab,[string]$Reviewer,[int]$Limit,[string]$Message,[long]$DeadlineUnixMs)
$ErrorActionPreference = 'Stop'
try {
    $launch = [IO.File]::Open((Join-Path $Lab 'terminal-launch.claim'), [IO.FileMode]::CreateNew)
    $launch.Dispose()
} catch [IO.IOException] {
    if ([IO.File]::Exists((Join-Path $Lab 'terminal-launch.claim'))) {
        throw 'This disposable approval tab was already launched. Close it instead of restarting it.'
    }
    throw
}
Get-ChildItem Env: | Where-Object { $_.Name -notin @('SystemRoot','WINDIR','COMSPEC','PATH','PATHEXT','WT_SESSION') } | ForEach-Object { Remove-Item -LiteralPath ('Env:' + $_.Name) }
$env:CODEX_HOME = $Profile
$env:LOCALAPPDATA = $AppData
$env:APPDATA = $AppData
$env:TEMP = $Lab
$env:TMP = $Lab
Set-Location -LiteralPath $Workspace
function RemainingApprovalMilliseconds {
    if ($DeadlineUnixMs -le 0) { return $Limit }
    $remaining = $DeadlineUnixMs - [DateTimeOffset]::UtcNow.ToUnixTimeMilliseconds()
    if ($remaining -le 0) { return 0 }
    return [int][Math]::Min([long]$Limit, $remaining)
}
if ((RemainingApprovalMilliseconds) -le 0) { throw 'The disposable approval deadline has expired.' }
Write-Host $Message
$info = New-Object System.Diagnostics.ProcessStartInfo
$info.FileName = $Codex
$info.WorkingDirectory = $Workspace
$info.Arguments = '--remote "unix://' + $Socket + '" --no-alt-screen resume ' + $Reviewer
$info.UseShellExecute = $false
$info.CreateNoWindow = $false
if ((RemainingApprovalMilliseconds) -le 0) { throw 'The disposable approval deadline has expired.' }
$native = [Diagnostics.Process]::Start($info)
if (!$native) { throw 'The official Codex client did not start' }
try {
    [IO.File]::WriteAllText((Join-Path $Lab 'terminal-ready.tmp'), [string]$native.Id + ' ' + [string]$native.StartTime.ToUniversalTime().ToFileTimeUtc())
    [IO.File]::Move((Join-Path $Lab 'terminal-ready.tmp'), (Join-Path $Lab 'terminal-ready'))
    if ($native.WaitForExit((RemainingApprovalMilliseconds))) { $exitCode = $native.ExitCode } else { $exitCode = 124 }
} finally {
    if (!$native.HasExited) { $native.Kill() }
    if (!$native.WaitForExit(2000)) { throw 'The disposable Codex process did not exit' }
}
[IO.File]::WriteAllText((Join-Path $Lab 'terminal-exit.tmp'), [string]$exitCode)
[IO.File]::Move((Join-Path $Lab 'terminal-exit.tmp'), (Join-Path $Lab 'terminal-exit'))
Write-Host ('Codex exited with code ' + $exitCode)
exit $exitCode
`

func TestDirectWorkerTerminalLauncherRejectsRestart(t *testing.T) {
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if _, err := os.Stat(powershell); errors.Is(err, os.ErrNotExist) {
		t.Skip("Windows PowerShell is required for the native terminal launcher")
	} else if err != nil {
		t.Fatal(err)
	}
	lab := t.TempDir()
	script := filepath.Join(lab, "open-reviewer.ps1")
	if err := os.WriteFile(script, []byte(directWorkerTerminalScript), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-NoLogo", "-NoProfile", "-File", script, filepath.Join(lab, "missing.exe"), filepath.Join(lab, "s.sock"),
		lab, lab, lab, lab, "12345678-abcd-7abc-8abc-123456789abc", "1000", "Disposable test command"}
	if output, err := exec.CommandContext(t.Context(), powershell, args...).CombinedOutput(); err == nil || !strings.Contains(string(output), "Disposable test command") {
		t.Fatalf("first launcher invocation did not reach native client startup: %s, %v", output, err)
	}
	if output, err := exec.CommandContext(t.Context(), powershell, args...).CombinedOutput(); err == nil ||
		!strings.Contains(string(output), "Close it instead of restarting it") || strings.Contains(string(output), "Disposable test command") {
		t.Fatalf("restart was not stopped before native client startup: %s, %v", output, err)
	}
	if _, err := os.Lstat(filepath.Join(lab, "terminal-ready")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed launch wrote a false terminal readiness marker: %v", err)
	}
}

func openDirectWorkerTerminal(t *testing.T, ctx context.Context, codex, socket, workspace, profile, appData, lab, thread, limit, title, message string, terminalParent ...string) (windows.Handle, func()) {
	t.Helper()
	terminal, err := exec.LookPath("wt.exe")
	if err != nil {
		t.Fatal("Windows Terminal is unavailable")
	}
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	script := filepath.Join(lab, "open-reviewer.ps1")
	if err := os.WriteFile(script, []byte(directWorkerTerminalScript), 0600); err != nil {
		t.Fatal("could not prepare the disposable native readiness command")
	}
	startCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	// Windows Terminal requires exact quoting for its child command line.
	startDirectory := filepath.Dir(lab)
	if len(terminalParent) == 1 {
		startDirectory = terminalParent[0]
	}
	if err := requireDirectCoordinatorPath(startDirectory); err != nil {
		t.Fatal("terminal requires the stable parent of the disposable lab")
	}
	args := []string{terminal, "-w", "new", "new-tab", "--title", title,
		"--suppressApplicationTitle", "-d", startDirectory, powershell, "-NoLogo", "-NoProfile", "-File", script,
		codex, socket, workspace, profile, appData, lab, thread, limit, message}
	if deadline, ok := ctx.Deadline(); ok {
		args = append(args, strconv.FormatInt(deadline.UnixMilli(), 10))
	}

	cmd := exec.CommandContext(startCtx, args[0], args[1:]...)
	if err := cmd.Run(); err != nil {
		t.Fatal("could not open Windows Terminal for the native readiness trial")
	}
	readyPath := filepath.Join(lab, "terminal-ready")
	ready := time.NewTimer(10 * time.Second)
	defer ready.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	for {
		if data, err := os.ReadFile(readyPath); err == nil && len(data) < 80 {
			fields := strings.Fields(string(data))
			if len(fields) == 2 {
				pid, pidErr := strconv.ParseUint(fields[0], 10, 32)
				created, timeErr := strconv.ParseUint(fields[1], 10, 64)
				if pidErr != nil || timeErr != nil || pid == 0 {
					t.Fatal("invalid disposable native process readback")
				}
				handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
				if err != nil {
					t.Fatal("the visible native client exited before readiness could be confirmed")
				}
				var start, exit, kernel, user windows.Filetime
				var image [4096]uint16
				size := uint32(len(image))
				if err := windows.GetProcessTimes(handle, &start, &exit, &kernel, &user); err != nil || uint64(start.HighDateTime)<<32|uint64(start.LowDateTime) != created ||
					windows.QueryFullProcessImageName(handle, 0, &image[0], &size) != nil || !samePath(windows.UTF16ToString(image[:size]), codex) {
					_ = windows.CloseHandle(handle)
					t.Fatal("could not correlate the visible official native process")
				}
				if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
					_ = windows.CloseHandle(handle)
					t.Fatal("the official native client exited before terminal readiness could be announced")
				}
				fmt.Printf("HARNESS_DIRECT_TERMINAL_STARTED thread=%s title=%q\n", thread, title)
				return handle, func() {
					defer windows.CloseHandle(handle)
					if state, _ := windows.WaitForSingleObject(handle, 0); state == uint32(windows.WAIT_TIMEOUT) {
						_ = windows.TerminateProcess(handle, 1)
						_, _ = windows.WaitForSingleObject(handle, 2000)
					}
				}
			}
		}
		select {
		case <-ready.C:
			t.Fatal("the visible terminal did not start the readiness command")
		case <-ctx.Done():
			t.Fatal("native readiness trial expired before terminal startup")
		case <-poll.C:
		}
	}
}

func TestDirectWorkerTerminalLauncherRejectsExpiredDeadline(t *testing.T) {
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	if _, err := os.Stat(powershell); errors.Is(err, os.ErrNotExist) {
		t.Skip("Windows PowerShell is required for the native terminal launcher")
	} else if err != nil {
		t.Fatal(err)
	}
	lab := t.TempDir()
	script := filepath.Join(lab, "open-reviewer.ps1")
	if err := os.WriteFile(script, []byte(directWorkerTerminalScript), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-NoLogo", "-NoProfile", "-File", script, filepath.Join(lab, "missing.exe"), filepath.Join(lab, "s.sock"),
		lab, lab, lab, lab, "12345678-abcd-7abc-8abc-123456789abc", "1000", "Disposable test command", "1"}
	output, err := exec.CommandContext(t.Context(), powershell, args...).CombinedOutput()
	if err == nil || !strings.Contains(string(output), "approval deadline has expired") || strings.Contains(string(output), "Disposable test command") {
		t.Fatalf("expired launcher reached native process startup: %s, %v", output, err)
	}
}
