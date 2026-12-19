package nativecontrol

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"agent-harness/internal/core"
)

// Exercise real transport loss only in an opt-in, anonymous private runtime.
// The send connection closes before its first-turn acknowledgement is read.
func TestInstalledFreshTransportAcknowledgementLoss(t *testing.T) {
	testInstalledFreshTransportAcknowledgementLoss(t, false, false)
}

func TestInstalledFullFreshAckLoss(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the production MXC preflight requires Windows")
	}
	t.Run("reviewer", func(t *testing.T) { testInstalledFreshTransportAcknowledgementLoss(t, true, false) })
	t.Run("writer", func(t *testing.T) { testInstalledFreshTransportAcknowledgementLoss(t, true, true) })
}

func testInstalledFreshTransportAcknowledgementLoss(t *testing.T, fullSubmission, writable bool) {
	t.Helper()
	if os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS") != "1" {
		t.Skip("explicit opt-in required for the isolated installed transport-loss probe")
	}
	root := t.TempDir()
	socketDir := filepath.Join(root, "s")
	if err := makePrivateSocketDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, "a.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd, home := newIsolatedAppServer(t, ctx, root, "unix://"+socket)
	cmd.Args = append(cmd.Args, "-c", `chatgpt_base_url="http://127.0.0.1:0/backend-api/"`)
	workspace := root
	if fullSubmission {
		harness := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
		if err := ValidateExecutable(harness); err != nil {
			t.Fatalf("full submission probe requires a freshly built Harness executable: %v", err)
		}
		workspace = filepath.Join(root, "review")
		project := filepath.Join(root, "project")
		for _, directory := range []string{workspace, project} {
			if err := os.Mkdir(directory, 0700); err != nil {
				t.Fatal(err)
			}
		}
		bootstrap := exec.CommandContext(ctx, harness, "bootstrap", "--project-root", project, "--profile", "disposable")
		bootstrap.Dir, bootstrap.Env = project, cmd.Env
		if err := bootstrap.Run(); err != nil {
			t.Fatalf("disposable Harness bootstrap failed: %v", err)
		}
		config, err := os.ReadFile(filepath.Join(project, ".codex", "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		config = append(config, []byte("enabled_tools = [\"task_delivery_status\", \"task_complete_native_handoff\"]\n")...)
		if err := os.WriteFile(filepath.Join(home, "config.toml"), config, 0600); err != nil {
			t.Fatal(err)
		}
		cmd.Args = append(cmd.Args, "-c", `windows.sandbox="mxc"`, "-c", "sandbox_workspace_write.network_access=false",
			"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true")
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for ready := time.Now().Add(5 * time.Second); ValidateControlSocket(socket) != nil; {
		if time.Now().After(ready) {
			t.Fatal("private fixture socket unavailable")
		}
		time.Sleep(25 * time.Millisecond)
	}
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	if observedHome, err := client.initializeWithExperimental(true); err != nil || !sameLocalPath(home, observedHome) {
		t.Fatalf("private fixture initialization: %v", err)
	}
	var account struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenAIAuth bool            `json:"requiresOpenaiAuth"`
	}
	if err := client.call("account/read", map[string]bool{"refreshToken": false}, &account); err != nil || !isNull(account.Account) || !account.RequiresOpenAIAuth {
		t.Fatalf("anonymous fixture identity unconfirmed: %v", err)
	}
	var thread string
	var required core.ProfileRuntime
	if fullSubmission {
		prepare := PrepareFreshSnapshotReviewer
		if writable {
			prepare = PrepareFreshWriter
		}
		provision, err := prepare(ctx, socket, workspace, home, core.ProfileRuntime{})
		if err != nil || provision.State != Observed || provision.Runtime == nil {
			t.Fatalf("production fresh worker preparation: %+v, %v", provision, err)
		}
		thread, required = provision.ThreadID, *provision.Runtime
		if err := conn.CloseNow(); err != nil {
			t.Fatal(err)
		}
		sendCtx, cancelSend := context.WithTimeout(ctx, inspectLimit)
		defer cancelSend()
		conn, err = dialControlSocket(sendCtx, socket)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		client = newSocketRPC(sendCtx, conn)
	} else {
		var started struct {
			Thread struct {
				ID, CWD string
				Turns   []json.RawMessage
			}
			ApprovalPolicy, ApprovalsReviewer string
			Sandbox                           struct {
				Type          string
				NetworkAccess bool
			}
		}
		if err := client.call("thread/start", map[string]any{"cwd": workspace, "sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user", "ephemeral": false}, &started); err != nil || !uuidPattern.MatchString(started.Thread.ID) || !sameLocalPath(workspace, started.Thread.CWD) || len(started.Thread.Turns) != 0 || started.ApprovalPolicy != "on-request" || started.ApprovalsReviewer != "user" || started.Sandbox.Type != "readOnly" || started.Sandbox.NetworkAccess {
			t.Fatalf("private fixture policy unconfirmed: %v", err)
		}
		thread = started.Thread.ID
		if err := checkUnusedFreshThread(client, workspace, thread); err != nil {
			t.Fatal(err)
		}
	}
	outbox := core.NewID()
	directive := "Return a short acknowledgement of this inert disposable qualification input; do not perform tools or file changes."
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(directive)))
	var accepted TurnState
	sends, acknowledgementReads, claims := 0, 0, 0
	preflight := map[string]int{}
	var readErr error
	originalSend, originalReceive := client.send, client.receive
	client.send = func(message any) error {
		request, ok := message.(map[string]any)
		if !ok {
			if notification, ok := message.(map[string]string); fullSubmission && sends == 0 && ok && notification["method"] == "initialized" {
				return originalSend(message)
			}
			t.Fatal("unexpected native message in transport fixture")
		}
		method, _ := request["method"].(string)
		if method != "turn/start" && fullSubmission && sends == 0 {
			preflight[method]++
			return originalSend(message)
		}
		sends++
		if method != "turn/start" || sends != 1 || (fullSubmission && claims != 1) {
			t.Fatal("unexpected operation in the first-turn loss fixture")
		}
		params, ok := request["params"].(map[string]any)
		if !ok || params["approvalPolicy"] != "on-request" || params["approvalsReviewer"] != "user" || params["cwd"] != workspace {
			t.Fatalf("native first-turn policy or workspace changed: %+v", params)
		}
		sandbox, ok := params["sandboxPolicy"].(map[string]any)
		if !ok || sandbox["networkAccess"] != false {
			t.Fatalf("native first-turn network policy changed: %+v", sandbox)
		}
		if writable {
			roots, ok := sandbox["writableRoots"].([]string)
			if sandbox["type"] != "workspaceWrite" || len(sandbox) != 5 || !ok || len(roots) != 1 || roots[0] != workspace ||
				sandbox["excludeTmpdirEnvVar"] != true || sandbox["excludeSlashTmp"] != true {
				t.Fatalf("native first-turn write scope changed: %+v", sandbox)
			}
		} else if sandbox["type"] != "readOnly" || len(sandbox) != 2 {
			t.Fatalf("native first-turn read-only scope changed: %+v", sandbox)
		}
		if err := originalSend(message); err != nil {
			return err
		}
		// Prove server acceptance without consuming the original client's reply.
		deadline := time.Now().Add(8 * time.Second)
		for {
			observed, err := InspectFreshSubmission(ctx, socket, workspace, home, thread, outbox, digest)
			if err == nil {
				accepted = observed
				break
			}
			if time.Now().After(deadline) || ctx.Err() != nil {
				return fmt.Errorf("original accepted input not independently confirmed: %w", err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		return conn.CloseNow()
	}
	client.receive = func() ([]byte, error) {
		if sends == 0 {
			return originalReceive()
		}
		acknowledgementReads++
		var frame []byte
		frame, readErr = originalReceive()
		return frame, readErr
	}
	var turn TurnState
	if fullSubmission {
		turn, err = startFreshSubmission(client, workspace, home, thread, writable, required, func() (string, string, error) {
			claims++
			if sends != 0 || preflight["mcpServerStatus/list"] != 1 || preflight["config/read"] != 1 || preflight["windowsSandbox/readiness"] != 1 {
				t.Fatalf("claim preceded the required preflight: %+v", preflight)
			}
			return outbox, directive, nil
		})
		if claims != 1 || preflight["thread/read"] < 4 || preflight["thread/turns/list"] != 2 {
			t.Fatalf("production preflight and post-claim idle recheck were not observed: claims=%d calls=%+v", claims, preflight)
		}
	} else {
		turn, err = startFreshTurn(client, thread, outbox, directive, map[string]any{"cwd": workspace, "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false}})
	}
	if err == nil || turn.ID != "" || sends != 1 || accepted.ID == "" || acknowledgementReads != 1 || readErr == nil {
		t.Fatalf("first-turn loss not confirmed: returned=%+v err=%v accepted=%+v sends=%d reads=%d transport=%v", turn, err, accepted, sends, acknowledgementReads, readErr)
	}
	recovered, err := InspectFreshSubmission(ctx, socket, workspace, home, thread, outbox, digest)
	if err != nil || recovered.ID != accepted.ID {
		t.Fatalf("original turn not recovered independently: %+v %v", recovered, err)
	}
	t.Logf("one native send, accepted turn %s on thread %s for outbox %s; original client lost acknowledgement; exact read-only recovery confirmed %s without resend", accepted.ID, thread, outbox, recovered.ID)
	if fullSubmission {
		t.Logf("production profile, MXC, restricted handoff catalog and unused-thread preflight completed; one claim and post-claim idle recheck observed")
	}
}
