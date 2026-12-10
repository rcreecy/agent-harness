package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testTurn = "00000000-0000-0000-0000-000000000001"

func TestInterruptTurnConfirmsOnlyExactTerminalState(t *testing.T) {
	workspace := t.TempDir()
	turnReply := func(id int, turn, status string) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[{"id":%q,"status":%q,"items":[]}]}}`, id, turn, status)
	}
	for _, tc := range []struct {
		name       string
		goal       string
		activeTurn string
		after      string
		state      State
		attempted  bool
	}{
		{"exact terminal", "paused", testTurn, turnReply(6, testTurn, "interrupted"), Observed, true},
		{"wrong live turn", "paused", anotherThread, "", Mismatch, false},
		{"Goal still active", "active", testTurn, "", Mismatch, false},
		{"ack without readback", "paused", testTurn, "", Unknown, true},
		{"different terminal turn", "paused", testTurn, turnReply(6, anotherThread, "interrupted"), Unknown, true},
		{"racing completion", "paused", testTurn, turnReply(6, testTurn, "completed"), Unknown, true},
		{"delayed terminal", "paused", testTurn, turnReply(6, testTurn, "inProgress") + "\n" + turnReply(7, testTurn, "interrupted"), Observed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join([]string{
				initializeReply, threadReply(testThread, workspace, `"active","activeFlags":[]`, "[]"),
				goalEditReply(3, testThread, "Disposable", tc.goal, "100"),
				turnReply(4, tc.activeTurn, "inProgress"), `{"id":5,"result":{}}`, tc.after,
			}, "\n")), &sent)
			result := interruptTurn(context.Background(), client, workspace, "", InterruptResult{State: Unknown, ThreadID: testThread, TurnID: testTurn})
			if result.State != tc.state || result.Attempted != tc.attempted ||
				(result.State == Observed && result.TurnStatus != "interrupted") ||
				(result.State != Observed && result.Reason == "") ||
				strings.Contains(sent.String(), `"turn/interrupt"`) != tc.attempted ||
				strings.Count(sent.String(), `"turn/interrupt"`) > 1 || strings.Contains(sent.String(), `"thread/goal/set"`) {
				t.Fatalf("unexpected interruption result %+v, calls %s", result, sent.String())
			}
		})
	}
}

func TestInterruptWritableTurnRejectsWrongProfileBeforeInspectingThread(t *testing.T) {
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(initializeReply+"\n"), &sent)
	result := interruptTurn(t.Context(), client, t.TempDir(), t.TempDir(), InterruptResult{State: Unknown, ThreadID: testThread, TurnID: testTurn})
	if result.State != Mismatch || result.Reason != "workspace_write_profile_mismatch" || result.Attempted ||
		strings.Contains(sent.String(), `"thread/read"`) || strings.Contains(sent.String(), `"turn/interrupt"`) {
		t.Fatalf("wrong profile reached native thread: %+v, calls %s", result, sent.String())
	}
}

func TestInterruptTurnThroughIsolatedSocket(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX") == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX for the isolated interruption probe")
	}
	root := t.TempDir()
	socketDir := filepath.Join(root, "s")
	if err := makePrivateSocketDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	socketPath := filepath.Join(socketDir, "a.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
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
		t.Fatal(err)
	}
	defer conn.CloseNow()
	setup := newSocketRPC(ctx, conn)
	threadID := provisionTestThread(t, setup, home, root)
	peerConn, err := dialControlSocket(ctx, socketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer peerConn.CloseNow()
	peerSetup := newSocketRPC(ctx, peerConn)
	peerID := provisionTestThread(t, peerSetup, home, root)
	active := startInertTurn(t, ctx, setup, socketPath, root, threadID)
	peerActive := startInertTurn(t, ctx, peerSetup, socketPath, root, peerID)
	wrong, err := InterruptTurn(ctx, socketPath, root, threadID, testTurn)
	if err != nil || wrong.State != Mismatch || wrong.Attempted || wrong.Reason != "expected_turn_is_not_active" {
		t.Fatalf("unexpected wrong-turn result: %+v %v", wrong, err)
	}
	interrupted, err := InterruptTurn(ctx, socketPath, root, threadID, active.ID)
	if err != nil || interrupted.State != Observed || !interrupted.Attempted || interrupted.TurnStatus != "interrupted" {
		t.Fatalf("expected native terminal readback: %+v %v", interrupted, err)
	}
	duplicate, err := InterruptTurn(ctx, socketPath, root, threadID, active.ID)
	if err != nil || duplicate.State != Mismatch || duplicate.Attempted {
		t.Fatalf("unexpected duplicate: %+v %v", duplicate, err)
	}
	observation, err := InspectWithTurn(ctx, socketPath, root, threadID)
	if err != nil || observation.State != Observed || observation.Turn == nil || observation.Turn.ID != active.ID ||
		observation.Turn.Status != "interrupted" || observation.Goal == nil || observation.Goal.Status != "paused" || observation.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected fresh native readback: %+v %v", observation, err)
	}
	peer, err := InspectWithTurn(ctx, socketPath, root, peerID)
	if err != nil || peer.State != Observed || peer.Thread.Status != "active" || peer.Turn == nil ||
		peer.Turn.ID != peerActive.ID || peer.Turn.Status != "inProgress" || peer.Goal == nil || peer.Goal.Status != "paused" || peer.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected peer state: %+v %v", peer, err)
	}
	t.Logf("native thread %s turn %s interrupted, wrong/duplicate suppressed, both Goals paused at zero tokens; peer thread %s turn %s still active",
		threadID, active.ID, peerID, peerActive.ID)
	if cleanup, err := InterruptTurn(ctx, socketPath, root, peerID, peerActive.ID); err != nil || cleanup.State != Observed {
		t.Fatalf("could not interrupt the peer during cleanup: %+v %v", cleanup, err)
	}
}

func startInertTurn(t *testing.T, ctx context.Context, setup *rpcClient, socket, root, threadID string) TurnState {
	t.Helper()
	if result, err := SetPausedGoal(ctx, socket, root, threadID, "Disposable interruption probe", 100); err != nil || result.State != Observed {
		t.Fatalf("could not persist disposable Goal: %+v %v", result, err)
	}
	var response json.RawMessage
	if err := setup.call("thread/goal/set", map[string]string{"threadId": threadID, "status": "active"}, &response); err != nil {
		t.Fatal(err)
	}
	active, err := waitForInertTurn(ctx, socket, root, threadID)
	if err != nil {
		t.Fatalf("expected exact live turn from fresh connection: %+v %v", active, err)
	}
	if result, err := SetPausedGoal(ctx, socket, root, threadID, "", 0); err != nil || result.State != Observed {
		t.Fatalf("could not pause disposable Goal: %+v %v", result, err)
	}
	return *active.Turn
}

func waitForInertTurn(ctx context.Context, socketPath, root, threadID string) (Inspection, error) {
	var observation Inspection
	for attempt := 0; attempt < 6; attempt++ {
		var err error
		observation, err = InspectWithTurn(ctx, socketPath, root, threadID)
		if err != nil || (observation.Turn != nil && observation.Turn.Status == "inProgress") {
			return observation, err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return observation, fmt.Errorf("disposable live turn did not appear")
}
