package nativecontrol

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agent-harness/internal/core"
)

// Exercise real transport loss only in an opt-in, anonymous private runtime.
// The send connection closes before its first-turn acknowledgement is read.
func TestInstalledFreshTransportAcknowledgementLoss(t *testing.T) {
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
	if err := client.call("thread/start", map[string]any{"cwd": root, "sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user", "ephemeral": false}, &started); err != nil || !uuidPattern.MatchString(started.Thread.ID) || !sameLocalPath(root, started.Thread.CWD) || len(started.Thread.Turns) != 0 || started.ApprovalPolicy != "on-request" || started.ApprovalsReviewer != "user" || started.Sandbox.Type != "readOnly" || started.Sandbox.NetworkAccess {
		t.Fatalf("private fixture policy unconfirmed: %v", err)
	}
	thread := started.Thread.ID
	if err := checkUnusedFreshThread(client, root, thread); err != nil {
		t.Fatal(err)
	}
	outbox := core.NewID()
	directive := "Return a short acknowledgement of this inert disposable qualification input; do not perform tools or file changes."
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(directive)))
	var accepted TurnState
	sends, acknowledgementReads := 0, 0
	var readErr error
	originalSend, originalReceive := client.send, client.receive
	client.send = func(message any) error {
		sends++
		request, ok := message.(map[string]any)
		if !ok || request["method"] != "turn/start" || sends != 1 {
			t.Fatal("unexpected operation in the first-turn loss fixture")
		}
		if err := originalSend(message); err != nil {
			return err
		}
		// Prove server acceptance without consuming the original client's reply.
		deadline := time.Now().Add(8 * time.Second)
		for {
			observed, err := InspectFreshSubmission(ctx, socket, root, home, thread, outbox, digest)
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
		acknowledgementReads++
		var frame []byte
		frame, readErr = originalReceive()
		return frame, readErr
	}
	turn, err := startFreshTurn(client, thread, outbox, directive, map[string]any{"cwd": root, "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false}})
	if err == nil || turn.ID != "" || sends != 1 || accepted.ID == "" || acknowledgementReads != 1 || readErr == nil {
		t.Fatalf("first-turn loss not confirmed: returned=%+v err=%v accepted=%+v sends=%d reads=%d transport=%v", turn, err, accepted, sends, acknowledgementReads, readErr)
	}
	recovered, err := InspectFreshSubmission(ctx, socket, root, home, thread, outbox, digest)
	if err != nil || recovered.ID != accepted.ID {
		t.Fatalf("original turn not recovered independently: %+v %v", recovered, err)
	}
	t.Logf("one native send, accepted turn %s on thread %s for outbox %s; original client lost acknowledgement; exact read-only recovery confirmed %s without resend", accepted.ID, thread, outbox, recovered.ID)
}
