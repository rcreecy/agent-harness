package nativecontrol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const testThread = "1a111111-1111-4111-8111-111111111111"
const anotherThread = "2b222222-2222-4222-8222-222222222222"
const initializeReply = `{"id":1,"result":{"userAgent":"fixture"}}`

func TestInspectConnectedRejectsReboundProfileBeforeThreadRead(t *testing.T) {
	workspace := t.TempDir()
	profile := t.TempDir()
	rebound := t.TempDir()
	for _, home := range []string{"", rebound} {
		var calls bytes.Buffer
		reply := fmt.Sprintf(`{"id":1,"result":{"userAgent":"fixture","codexHome":%q}}`, home)
		result := inspectConnected(newRPCClient(strings.NewReader(reply+"\n"), &calls), workspace, testThread, profile, true, false)
		if result.State != Mismatch || result.Reason != "native_profile_unconfirmed" || strings.Contains(calls.String(), "thread/") {
			t.Fatalf("wrong App Server profile permitted metadata read: %+v, %s", result, calls.String())
		}
	}
}

func newRPCClient(in io.Reader, out io.Writer) *rpcClient {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), maxFrameBytes)
	return &rpcClient{
		send: json.NewEncoder(out).Encode,
		receive: func() ([]byte, error) {
			if scanner.Scan() {
				return scanner.Bytes(), nil
			}
			if err := scanner.Err(); err != nil {
				return nil, err
			}
			return nil, io.EOF
		},
	}
}

func threadReply(id, cwd, status, turns string) string {
	return fmt.Sprintf(`{"id":2,"result":{"thread":{"id":%q,"cwd":%q,"ephemeral":false,"status":{"type":%s},"turns":%s}}}`, id, cwd, status, turns)
}

func TestNativeInspectorReadsOnlyVerifiedThreadAndGoal(t *testing.T) {
	workspace := t.TempDir()
	thread := threadReply(testThread, workspace, `"active","activeFlags":["waitingOnApproval"]`, "[]")
	goal := fmt.Sprintf(`{"id":3,"result":{"goal":{"threadId":%q,"status":"paused","tokenBudget":100,"tokensUsed":12,"timeUsedSeconds":3,"objective":"private goal sentinel"}}}`, testThread)
	in := strings.NewReader(initializeReply + "\n" + `{"method":"thread/goal/updated","params":{"objective":"notify sentinel"}}` + "\n" + thread + "\n" + goal)
	var calls bytes.Buffer
	client := newRPCClient(in, &calls)
	if _, err := client.initialize(); err != nil {
		t.Fatal(err)
	}
	view := inspectThread(client, workspace, testThread)
	if view.State != Observed || view.Thread == nil || view.Thread.Status != "active" || view.Thread.Ephemeral ||
		len(view.Thread.ActiveFlags) != 1 || view.Thread.ActiveFlags[0] != "waitingOnApproval" ||
		view.Goal == nil || view.Goal.Status != "paused" || view.Goal.TokenBudget == nil ||
		*view.Goal.TokenBudget != 100 || view.Goal.TokensUsed != 12 || view.Goal.TimeUsedSeconds != 3 {
		t.Fatalf("unexpected observation: %+v", view)
	}
	data, err := json.Marshal(view)
	if err != nil || bytes.Contains(data, []byte("sentinel")) || bytes.Contains(data, []byte("objective")) {
		t.Fatalf("observation contains private goal or transcript data: %s", data)
	}
	decoder := json.NewDecoder(&calls)
	for _, method := range []string{"initialize", "initialized", "thread/read", "thread/goal/get"} {
		var request struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := decoder.Decode(&request); err != nil || request.Method != method {
			t.Fatalf("expected only read sequence, got %v with %v", request, err)
		}
		if method == "thread/read" && (request.Params["includeTurns"] != false || request.Params["threadId"] != testThread) {
			t.Fatalf("unexpected native thread read: %v", request.Params)
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected extra request: %v", err)
	}
}

func TestNativeWaitRequiresMatchingFreshThreadAndTurn(t *testing.T) {
	workspace := t.TempDir()
	const wait = `"active","activeFlags":["waitingOnApproval"]`
	for _, tc := range []struct {
		name, status, id string
		confirmed        bool
	}{
		{"same wait and turn", wait, anotherThread, true},
		{"different turn", wait, testThread, false},
		{"approval flag cleared", `"active"`, anotherThread, false},
		{"worker now idle", `"idle"`, anotherThread, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			responses := []string{
				fmt.Sprintf(`{"id":1,"result":{"data":[{"id":%q,"status":"inProgress"}]}}`, anotherThread),
				threadReply(testThread, workspace, tc.status, "[]"),
				fmt.Sprintf(`{"id":3,"result":{"data":[{"id":%q,"status":"inProgress"}]}}`, tc.id),
			}
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(responses, "\n")+"\n"), &sent)
			initial := Inspection{State: Observed, Thread: &ThreadState{Status: "active", ActiveFlags: []string{"waitingOnApproval"}}}
			readLatestExecution(client, workspace, testThread, &initial)
			if initial.WaitConfirmed != tc.confirmed || initial.Turn == nil || initial.Turn.ID != anotherThread {
				t.Fatalf("unexpected observation: %+v", initial)
			}
			if !strings.Contains(sent.String(), `"includeTurns":false`) || strings.Contains(sent.String(), "thread/resume") || strings.Contains(sent.String(), "thread/items/list") {
				t.Fatalf("wait inspection exceeded its metadata scope: %s", sent.String())
			}
		})
	}
}

func TestNativeInspectorFencesThreadBeforeGoalRead(t *testing.T) {
	workspace := t.TempDir()
	cases := []struct {
		name  string
		reply string
		want  State
	}{
		{"other thread", threadReply(anotherThread, workspace, `"idle"`, "[]"), Mismatch},
		{"other workspace", threadReply(testThread, filepath.Join(workspace, "another"), `"idle"`, "[]"), Mismatch},
		{"relative workspace", threadReply(testThread, "relative", `"idle"`, "[]"), Unknown},
		{"foreign transcript", threadReply(testThread, workspace, `"idle"`, `[{"secret":"ignore"}]`), Unknown},
		{"unknown status", threadReply(testThread, workspace, `"newType"`, "[]"), Unknown},
		{"unavailable", `{"id":2,"error":{"code":-32600,"message":"private path"}}`, Unknown},
		{"unexpected approval request", `{"id":50,"method":"item/commandExecution/requestApproval"}`, Unknown},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var calls bytes.Buffer
			client := newRPCClient(strings.NewReader(initializeReply+"\n"+tt.reply), &calls)
			if _, err := client.initialize(); err != nil {
				t.Fatal(err)
			}
			view := inspectThread(client, workspace, testThread)
			if view.State != tt.want || view.Thread != nil || view.Goal != nil || view.Reason == "" ||
				strings.Count(calls.String(), "\n") != 3 || strings.Contains(calls.String(), "thread/goal/") {
				t.Fatalf("read was not fenced: %+v, requests %s", view, calls.String())
			}
		})
	}
}

func TestNativeInspectorDistinguishesAbsentUnknownAndMismatchedGoal(t *testing.T) {
	workspace := t.TempDir()
	cases := []struct {
		reply string
		want  State
	}{
		{`{"id":3,"result":{"goal":null}}`, Observed},
		{`{"id":3,"result":{}}`, Unknown},
		{`{"id":3,"error":{"code":-32601,"message":"not supported"}}`, Unknown},
		{`{"id":3,"result":{"goal":{"threadId":"` + anotherThread + `","status":"active","tokensUsed":0,"timeUsedSeconds":0}}}`, Mismatch},
		{`{"id":3,"result":{"goal":{"threadId":"` + testThread + `","status":"active","tokensUsed":-1,"timeUsedSeconds":0}}}`, Unknown},
	}
	for _, tt := range cases {
		client := newRPCClient(strings.NewReader(initializeReply+"\n"+threadReply(testThread, workspace, `"notLoaded"`, "[]")+"\n"+tt.reply), io.Discard)
		if _, err := client.initialize(); err != nil {
			t.Fatal(err)
		}
		view := inspectThread(client, workspace, testThread)
		if view.State != tt.want || view.Thread == nil || view.Thread.Status != "notLoaded" || view.Goal != nil {
			t.Errorf("%s: unexpected goal result %+v", tt.reply, view)
		}
	}
}

func TestNativeInspectorBoundsRPCOutput(t *testing.T) {
	for _, prefix := range []string{
		strings.Repeat(" ", maxFrameBytes+1) + "\n",
		strings.Repeat(`{"method":"ignored"}`+"\n", maxFrames),
		`{"id":2,"result":{"userAgent":"uncorrelated"}}` + "\n",
	} {
		client := newRPCClient(strings.NewReader(prefix+initializeReply), io.Discard)
		if _, err := client.initialize(); err == nil {
			t.Error("accepted an oversized frame, excessive notifications, or uncorrelated reply")
		}
	}
}

func TestNativeInspectorValidatesPathsAndDoesNotDiscoverDefaultDaemon(t *testing.T) {
	workspace := t.TempDir()
	socket := filepath.Join(workspace, "missing.sock")
	invalid := []string{"relative.sock", workspace + string(filepath.Separator) + ".." + string(filepath.Separator) + "control.sock"}
	if runtime.GOOS == "windows" {
		invalid = append(invalid, `\\server\share\socket`, `\\.\pipe\socket`, socket+":stream", socket+".", filepath.Join(workspace, "NUL"))
	}
	for _, path := range invalid {
		if _, err := Inspect(context.Background(), path, workspace, testThread); err == nil {
			t.Errorf("accepted invalid socket path %q", path)
		}
	}
	view, err := Inspect(context.Background(), socket, workspace, testThread)
	if err != nil || view.State != Unknown || view.Reason != "control_socket_unavailable" {
		t.Fatalf("missing explicit socket did not fail safely: %+v, %v", view, err)
	}
	if err := os.WriteFile(socket, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(context.Background(), socket, workspace, testThread); err == nil {
		t.Fatal("inspector accepted a regular file as a control socket")
	}
}

func newIsolatedAppServer(t *testing.T, ctx context.Context, root, listen string) (*exec.Cmd, string) {
	t.Helper()
	exe := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	if exe == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX to an explicit Codex executable for the isolated runtime probe")
	}
	if err := ValidateExecutable(exe); err != nil {
		t.Fatalf("invalid executable for isolated runtime probe: %v", err)
	}
	home := filepath.Join(root, "codex")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "app-server", "--listen", listen,
		"--disable", "apps", "--disable", "hooks", "--disable", "plugins",
		"-c", `cli_auth_credentials_store="file"`, "-c", `openai_base_url="http://127.0.0.1:0/v1"`)
	cmd.Dir = root
	cmd.Env = []string{"CODEX_HOME=" + home, "APPDATA=" + root, "LOCALAPPDATA=" + root, "TEMP=" + root, "TMP=" + root}
	for _, name := range []string{"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATH", "PATHEXT"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.WaitDelay = time.Second
	return cmd, home
}

func TestNativeInspectorWithIsolatedAppServer(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd, home := newIsolatedAppServer(t, ctx, root, "stdio://")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopClosing := context.AfterFunc(ctx, func() {
		_ = in.Close()
		_ = out.Close()
	})
	defer stopClosing()
	defer func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("isolated runtime shutdown: %v", err)
		}
	}()
	client := newRPCClient(out, in)
	threadID := provisionTestThread(t, client, home, root)
	view := inspectThread(client, root, threadID)
	if view.State != Observed || view.Thread == nil || view.Thread.Status != "idle" || view.Goal != nil {
		t.Fatalf("unexpected runtime readback: %+v", view)
	}
}

func provisionTestThread(t *testing.T, client *rpcClient, home, root string) string {
	t.Helper()
	observedHome, err := client.initialize()
	if err != nil || !sameLocalPath(home, observedHome) {
		t.Fatalf("runtime did not confirm the disposable Codex home: %v", err)
	}
	var account struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenAIAuth bool            `json:"requiresOpenaiAuth"`
	}
	if err := client.call("account/read", map[string]bool{"refreshToken": false}, &account); err != nil ||
		!isNull(account.Account) || !account.RequiresOpenAIAuth {
		t.Fatalf("isolated app-server was not confirmed unauthenticated: %v", err)
	}
	// The test provisions only a disposable no-turn thread. The inspector
	// then uses the same thread and Goal read RPCs as the product.
	var started struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := client.call("thread/start", map[string]any{
		"cwd": root, "sandbox": "read-only", "approvalPolicy": "on-request", "ephemeral": false,
	}, &started); err != nil || !uuidPattern.MatchString(started.Thread.ID) {
		t.Fatalf("no confirmed fixture thread: %v", err)
	}
	return started.Thread.ID
}

func TestNativeInspectorSocket(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX") == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX for the isolated Unix socket runtime probe")
	}
	root := t.TempDir()
	socketDir := filepath.Join(root, "s")
	if err := makePrivateSocketDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(socketDir, "a.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd, home := newIsolatedAppServer(t, ctx, root, "unix://"+socketPath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	ready := time.Now().Add(5 * time.Second)
	for {
		info, err := os.Lstat(socketPath)
		if err == nil && info.Mode()&os.ModeSocket != 0 {
			break
		}
		if time.Now().After(ready) {
			t.Fatal("isolated App Server did not create its private Unix socket")
		}
		time.Sleep(25 * time.Millisecond)
	}
	conn, err := dialControlSocket(ctx, socketPath)
	if err != nil {
		t.Fatalf("isolated App Server WebSocket upgrade: %v", err)
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	threadID := provisionTestThread(t, client, home, root)
	if err := client.call("thread/goal/set", map[string]any{
		"threadId": threadID, "objective": "Inert socket inspection sentinel", "status": "paused", "tokenBudget": 100,
	}, new(any)); err != nil {
		t.Fatalf("could not create paused disposable Goal: %v", err)
	}
	result, err := Inspect(ctx, socketPath, root, threadID)
	if err != nil || result.State != Observed || result.Thread == nil || result.Thread.Status != "idle" ||
		result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokenBudget == nil ||
		*result.Goal.TokenBudget != 100 || result.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected Unix socket observation: %+v, %v", result, err)
	}
}
