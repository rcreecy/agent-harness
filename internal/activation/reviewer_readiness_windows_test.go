//go:build windows

package activation

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func probeDirectReviewerTerminal(t *testing.T, ctx context.Context, codex, socket, workspace, profile, appData, lab, reviewer string) {
	t.Helper()
	terminal, err := exec.LookPath("wt.exe")
	if err != nil {
		t.Fatal("Windows Terminal is unavailable")
	}
	powershell := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	script := filepath.Join(lab, "open-reviewer.ps1")
	arguments := append([]string{"--no-alt-screen"}, productiveReviewerTerminalArgs(codex, socket, workspace, reviewer, false)[1:]...)
	argvJSON, err := json.Marshal(windows.ComposeCommandLine(arguments))
	if err != nil {
		t.Fatal(err)
	}
	argv := base64.StdEncoding.EncodeToString(argvJSON)
	const launch = `param([string]$Codex,[string]$Workspace,[string]$Profile,[string]$AppData,[string]$Lab,[string]$Argv)
$ErrorActionPreference = 'Stop'
Get-ChildItem Env: | Where-Object { $_.Name -notin @('SystemRoot','WINDIR','COMSPEC','PATH','PATHEXT','WT_SESSION') } | ForEach-Object { Remove-Item -LiteralPath ('Env:' + $_.Name) }
$env:CODEX_HOME = $Profile
$env:LOCALAPPDATA = $AppData
$env:APPDATA = $AppData
$env:TEMP = $Lab
$env:TMP = $Lab
$env:USERPROFILE = $Profile
Set-Location -LiteralPath $Workspace
Write-Host 'Opening the disposable reviewer for readiness only. Please do not send a message.'
$info = New-Object System.Diagnostics.ProcessStartInfo
$info.FileName = $Codex
$info.WorkingDirectory = $Workspace
$info.Arguments = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($Argv)) | ConvertFrom-Json
$info.UseShellExecute = $false
$info.CreateNoWindow = $false
$native = [Diagnostics.Process]::Start($info)
if (!$native) { throw 'The official Codex client did not start' }
try {
    [IO.File]::WriteAllText((Join-Path $Lab 'terminal-ready.tmp'), [string]$native.Id + ' ' + [string]$native.StartTime.ToUniversalTime().ToFileTimeUtc())
    [IO.File]::Move((Join-Path $Lab 'terminal-ready.tmp'), (Join-Path $Lab 'terminal-ready'))
    if ($native.WaitForExit(43000)) { $exitCode = $native.ExitCode } else { $exitCode = 124 }
} finally {
    if (!$native.HasExited) { $native.Kill() }
    if (!$native.WaitForExit(2000)) { throw 'The disposable Codex process did not exit' }
}
[IO.File]::WriteAllText((Join-Path $Lab 'terminal-exit.tmp'), [string]$exitCode)
[IO.File]::Move((Join-Path $Lab 'terminal-exit.tmp'), (Join-Path $Lab 'terminal-exit'))
Write-Host ('Codex exited with code ' + $exitCode)
exit $exitCode
`
	if err := os.WriteFile(script, []byte(launch), 0600); err != nil {
		t.Fatal("could not prepare the disposable native readiness command")
	}
	startCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	// Windows Terminal requires exact quoting for its child command line.
	args := []string{terminal, "-w", "new", "new-tab", "--title", "Agent Harness native readiness",
		"--suppressApplicationTitle", "-d", workspace, powershell, "-NoLogo", "-NoProfile", "-File", script,
		codex, workspace, profile, appData, lab, argv}
	cmd := exec.CommandContext(startCtx, args[0], args[1:]...)
	if err := cmd.Run(); err != nil {
		t.Fatal("could not open Windows Terminal for the native readiness trial")
	}
	readyPath := filepath.Join(lab, "terminal-ready")
	exitPath := filepath.Join(lab, "terminal-exit")
	ready := time.NewTimer(10 * time.Second)
	defer ready.Stop()
	poll := time.NewTicker(100 * time.Millisecond)
	defer poll.Stop()
	var process windows.Handle
	for {
		if data, err := os.ReadFile(readyPath); err == nil && len(data) < 80 {
			fields := strings.Fields(string(data))
			if len(fields) == 2 {
				pid, pidErr := strconv.ParseUint(fields[0], 10, 32)
				created, timeErr := strconv.ParseUint(fields[1], 10, 64)
				if pidErr != nil || timeErr != nil || pid == 0 {
					t.Fatal("invalid disposable native process readback")
				}
				handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
				if err != nil {
					t.Fatal("the visible native client exited before readiness could be confirmed")
				}
				defer windows.CloseHandle(handle)
				var start, exit, kernel, user windows.Filetime
				var image [4096]uint16
				size := uint32(len(image))
				if err := windows.GetProcessTimes(handle, &start, &exit, &kernel, &user); err != nil || uint64(start.HighDateTime)<<32|uint64(start.LowDateTime) != created ||
					windows.QueryFullProcessImageName(handle, 0, &image[0], &size) != nil || !samePath(windows.UTF16ToString(image[:size]), codex) {
					t.Fatal("could not correlate the visible official native process")
				}
				process = handle
				break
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
	// The unguessable disposable directory contains only the owned launcher.
	// The native client receives no task, input or permission response here.
	fmt.Printf("HARNESS_DIRECT_TERMINAL_STARTED reviewer=%s\n", reviewer)
	window := time.NewTimer(47 * time.Second)
	defer window.Stop()
	for {
		select {
		case <-window.C:
			t.Fatal("disposable terminal did not record its bounded exit")
		case <-ctx.Done():
			t.Fatal("native readiness observation expired")
		case <-poll.C:
			if raw, err := os.ReadFile(exitPath); err == nil && len(raw) < 16 {
				code, err := strconv.Atoi(strings.TrimSpace(string(raw)))
				if err != nil {
					t.Fatal("the native client returned invalid exit metadata")
				}
				if code != 0 && code != 124 {
					t.Fatalf("the native client exited with code %d during readiness", code)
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
