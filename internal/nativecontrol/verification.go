package nativecontrol

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// ErrVerificationStillUncertain leaves the caller's disposable directory
// fenced until it can establish that the runtime has no remaining processes.
var ErrVerificationStillUncertain = errors.New("isolated verification runtime did not shut down cleanly")

// VerifyReadOnly runs a caller-authorized local recipe in an owned, unsigned
// MXC App Server. A caller must establish custody of its disposable parent.
// Command output is omitted from evidence. Only an exact bounded exit code is
// returned. The recipe receives the snapshot path as data from a neutral cwd.
func VerifyReadOnly(ctx context.Context, codex, parent, snapshot string, argv []string, timeout time.Duration) (int, error) {
	return verifyReadOnly(ctx, codex, parent, snapshot, argv, timeout, func(run func() error) error { return run() })
}

// VerifyReadOnlyAuthorized lets the owner serialize helper start and native
// submission with revocation, independently of RPC readback.
func VerifyReadOnlyAuthorized(ctx context.Context, codex, parent, snapshot string, argv []string, timeout time.Duration,
	submit func(func() error) error) (int, error) {
	return verifyReadOnly(ctx, codex, parent, snapshot, argv, timeout, submit)
}

func verifyReadOnly(ctx context.Context, codex, parent, snapshot string, argv []string, timeout time.Duration,
	submit func(func() error) error) (int, error) {
	if runtime.GOOS != "windows" || timeout < time.Second || timeout > time.Minute || len(argv) == 0 ||
		ValidateExecutable(codex) != nil || ValidateExecutable(argv[0]) != nil ||
		!IsDirectLocalDirectory(parent) || !IsDirectLocalDirectory(snapshot) || !sameLocalPath(filepath.Dir(snapshot), parent) {
		return 0, errors.New("verification requires bounded Windows MXC execution and a direct owned snapshot")
	}
	home := filepath.Join(parent, "codex")
	local := filepath.Join(parent, "local")
	for _, path := range []string{home, local} {
		if err := os.Mkdir(path, 0700); err != nil {
			return 0, err
		}
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[windows]\nsandbox = \"mxc\"\n"), 0600); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, codex, "app-server", "--listen", "stdio://", "--disable", "apps", "--disable", "hooks", "--disable", "plugins",
		"-c", `project_root_markers=[]`, "-c", `cli_auth_credentials_store="file"`,
		"-c", `openai_base_url="http://127.0.0.1:0/v1"`, "-c", `chatgpt_base_url="http://127.0.0.1:0/backend-api/"`)
	// Start outside the candidate tree, which has no authority over App Server configuration.
	cmd.Dir = local
	cmd.Env = []string{"CODEX_HOME=" + home, "LOCALAPPDATA=" + local, "APPDATA=" + local, "TEMP=" + local, "TMP=" + local}
	for _, name := range []string{"SystemRoot", "SystemDrive", "WINDIR", "COMSPEC", "PATHEXT"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	defer out.Close()
	startErr := submit(cmd.Start)
	if startErr != nil {
		if cmd.Process != nil {
			_ = in.Close()
			_ = out.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return 0, errors.Join(startErr, ErrVerificationStillUncertain)
		}
		return 0, startErr
	}
	stopClose := context.AfterFunc(ctx, func() { _ = in.Close(); _ = out.Close() })
	defer stopClose()
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), maxFrameBytes)
	client := rpcClient{send: json.NewEncoder(in).Encode, receive: func() ([]byte, error) {
		if scanner.Scan() {
			return scanner.Bytes(), nil
		}
		if err := scanner.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}}
	code, observeErr := verifyReadOnlyCommand(&client, home, local, snapshot, argv, timeout, submit)
	_ = in.Close()
	// Drain the pipe so shutdown cannot block on out-of-band output.
	_, _ = io.Copy(io.Discard, io.LimitReader(out, maxFrameBytes))
	_ = out.Close()
	if err := cmd.Wait(); err != nil || ctx.Err() != nil {
		return 0, ErrVerificationStillUncertain
	}
	return code, observeErr
}

func verifyReadOnlyCommand(client *rpcClient, home, cwd, snapshot string, argv []string, timeout time.Duration,
	submit func(func() error) error) (int, error) {
	if observed, err := client.initialize(); err != nil || !sameLocalPath(home, observed) {
		return 0, errors.New("verification runtime did not confirm its disposable home")
	}
	var account struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenAIAuth bool            `json:"requiresOpenaiAuth"`
	}
	if err := client.call("account/read", map[string]bool{"refreshToken": false}, &account); err != nil || !isNull(account.Account) || !account.RequiresOpenAIAuth {
		return 0, errors.New("verification runtime did not confirm an unsigned account")
	}
	if checkMXCWorkspace(client, cwd) != "" {
		return 0, errors.New("verification runtime did not confirm effective Windows MXC readiness")
	}
	send := client.send
	var submissionErr error
	attempted := false
	client.send = func(request any) error {
		submissionErr = submit(func() error {
			attempted = true
			return send(request)
		})
		return submissionErr
	}
	defer func() { client.send = send }()
	started := time.Now()
	var reply struct{ ExitCode *int }
	if err := client.call("command/exec", map[string]any{"command": argv, "cwd": cwd, "timeoutMs": timeout.Milliseconds(), "outputBytesCap": 4096,
		"env":           map[string]string{"AGENT_HARNESS_CHECK_SNAPSHOT": snapshot},
		"sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false}}, &reply); err != nil || reply.ExitCode == nil {
		if attempted {
			return 0, errors.Join(ErrVerificationStillUncertain, submissionErr)
		}
		if submissionErr != nil {
			return 0, submissionErr
		}
		return 0, errors.New("verification runtime did not confirm command exit")
	}
	if time.Since(started) >= timeout || *reply.ExitCode < 0 || *reply.ExitCode > 125 {
		return 0, errors.New("verification command did not return a bounded application exit before its deadline")
	}
	return *reply.ExitCode, nil
}
