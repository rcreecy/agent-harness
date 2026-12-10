package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestManagedGoalPauseRefusesWrongProfile(t *testing.T) {
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(initializeReply+"\n"), &sent)
	result := setPausedGoal(t.Context(), client, t.TempDir(), t.TempDir(), testThread, "", 0)
	if result.State != Mismatch || result.Attempted || result.Reason != "workspace_write_profile_mismatch" || strings.Contains(sent.String(), "thread/read") {
		t.Fatalf("wrong profile reached native thread: %+v, calls %s", result, sent.String())
	}
}

func TestSetPausedGoalPreservesObjectiveAndBudgetDuringPause(t *testing.T) {
	workspace := t.TempDir()
	var sent bytes.Buffer
	replies := []string{
		initializeReply,
		threadReply(testThread, workspace, `"active","activeFlags":["waitingOnApproval"]`, "[]"),
		goalEditReply(3, testThread, "Existing Goal", "active", "75"),
		goalEditReply(4, testThread, "Existing Goal", "paused", "75"),
		goalEditReply(5, testThread, "Existing Goal", "paused", "75"),
	}
	client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
	result := setPausedGoal(context.Background(), client, workspace, "", testThread, "", 0)
	if result.State != Observed || !result.Attempted || result.ThreadID != testThread ||
		result.Thread == nil || result.Thread.Status != "active" || result.Goal == nil ||
		result.Goal.Status != "paused" || result.Goal.TokenBudget == nil || *result.Goal.TokenBudget != 75 {
		t.Fatalf("unexpected pause result %+v", result)
	}
	var write map[string]any
	decoder := json.NewDecoder(&sent)
	for {
		var request struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := decoder.Decode(&request); err != nil {
			if err == io.EOF {
				break
			}
			t.Fatal(err)
		}
		if request.Method == "thread/goal/set" {
			if write != nil {
				t.Fatal("Goal write was repeated")
			}
			write = request.Params
		}
		if strings.HasPrefix(request.Method, "turn/") {
			t.Fatalf("pausing the Goal touched a turn: %s", request.Method)
		}
	}
	if len(write) != 2 || write["threadId"] != testThread || write["status"] != "paused" {
		t.Fatalf("pause sent unexpected fields: %v", write)
	}
	encoded, err := json.Marshal(result)
	if err != nil || bytes.Contains(encoded, []byte("Existing Goal")) {
		t.Fatal("Goal objective was exposed in the result", err)
	}
}

func TestSetPausedGoalFencesWritesAndReadback(t *testing.T) {
	workspace := t.TempDir()
	existing := goalEditReply(3, testThread, "Before", "active", "75")
	matchingWrite := goalEditReply(4, testThread, "After", "paused", "120")
	matchingRead := goalEditReply(5, testThread, "After", "paused", "120")
	cases := []struct {
		name      string
		at        int
		reply     string
		objective string
		budget    int64
		state     State
		attempted bool
	}{
		{"initial", 2, `{"id":3,"result":{"goal":null}}`, "After", 120, Observed, true},
		{"amend", 2, existing, "After", 120, Observed, true},
		{"other workspace", 1, threadReply(testThread, filepath.Join(workspace, "other"), `"idle"`, "[]"), "After", 120, Mismatch, false},
		{"other thread", 1, threadReply(anotherThread, workspace, `"idle"`, "[]"), "After", 120, Mismatch, false},
		{"active thread objective change", 1, threadReply(testThread, workspace, `"active","activeFlags":["waitingOnApproval"]`, "[]"), "After", 0, Mismatch, false},
		{"active thread budget change", 1, threadReply(testThread, workspace, `"active","activeFlags":[]`, "[]"), "", 120, Mismatch, false},
		{"metadata unavailable", 1, `{"id":2,"result":{"thread":{}}}`, "After", 120, Unknown, false},
		{"foreign prior Goal", 2, goalEditReply(3, anotherThread, "Before", "active", "75"), "After", 120, Mismatch, false},
		{"pause absent Goal", 2, `{"id":3,"result":{"goal":null}}`, "", 0, Mismatch, false},
		{"matching paused Goal", 2, goalEditReply(3, testThread, "After", "paused", "120"), "After", 120, Observed, false},
		{"lost write result", 3, "", "After", 120, Unknown, true},
		{"missing write metadata", 3, `{"id":4,"result":{}}`, "After", 120, Unknown, true},
		{"wrong write budget", 3, goalEditReply(4, testThread, "After", "paused", "121"), "After", 120, Mismatch, true},
		{"wrong readback objective", 4, goalEditReply(5, testThread, "Unexpected", "paused", "120"), "After", 120, Mismatch, true},
		{"active readback", 4, goalEditReply(5, testThread, "After", "active", "120"), "After", 120, Mismatch, true},
		{"readback unavailable", 4, "", "After", 120, Unknown, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			replies := []string{
				initializeReply, threadReply(testThread, workspace, `"idle"`, "[]"),
				existing, matchingWrite, matchingRead,
			}
			if tc.reply == "" {
				replies = replies[:tc.at]
			} else {
				replies[tc.at] = tc.reply
			}
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
			result := setPausedGoal(context.Background(), client, workspace, "", testThread, tc.objective, tc.budget)
			if result.State != tc.state || result.Attempted != tc.attempted ||
				strings.Contains(sent.String(), "thread/goal/set") != tc.attempted ||
				strings.Count(sent.String(), "thread/goal/set") > 1 || strings.Contains(sent.String(), "turn/") {
				t.Fatalf("unfenced result %+v, calls %s", result, sent.String())
			}
			if tc.state != Observed && (result.Goal != nil || result.Reason == "") {
				t.Fatalf("unconfirmed result contained a Goal or omitted its reason: %+v", result)
			}
		})
	}
}

func TestSetPausedGoalValidatesInputBeforeAccessingSocket(t *testing.T) {
	workspace := t.TempDir()
	socket := filepath.Join(workspace, "missing.sock")
	for _, input := range []struct {
		thread    string
		objective string
		budget    int64
	}{
		{"not-a-uuid", "Goal", 1},
		{testThread, "Goal", -1},
		{testThread, "   ", 1},
		{testThread, strings.Repeat("é", maxGoalObjectiveChars+1), 1},
		{testThread, string([]byte{0xff}), 1},
	} {
		if result, err := SetPausedGoal(context.Background(), socket, workspace, input.thread, input.objective, input.budget); err == nil || result.Attempted {
			t.Fatalf("accepted invalid input %+v with outcome %+v, %v", input, result, err)
		}
	}
	result, err := SetPausedGoal(context.Background(), socket, workspace, testThread, "Goal", 0)
	if err != nil || result.State != Unknown || result.Attempted || result.Reason != "control_socket_unavailable" {
		t.Fatalf("unavailable control socket did not fail closed: %+v, %v", result, err)
	}
}

func TestSetPausedGoalThroughIsolatedSocket(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX") == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX for the isolated Goal edit probe")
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
		t.Fatal(err)
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	threadID := provisionTestThread(t, client, home, root)
	for _, operation := range []struct {
		objective string
		budget    int64
		attempted bool
	}{
		{"Initial disposable Goal", 0, true},
		{"Amended disposable Goal", 100, true},
		{"", 120, true},
		{"", 0, false},
	} {
		result, err := SetPausedGoal(ctx, socketPath, root, threadID, operation.objective, operation.budget)
		if err != nil || result.State != Observed || result.Attempted != operation.attempted ||
			result.ThreadID != threadID || result.Thread == nil || result.Thread.Status != "idle" ||
			result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokensUsed != 0 ||
			(operation.budget > 0 && (result.Goal.TokenBudget == nil || *result.Goal.TokenBudget != operation.budget)) {
			t.Fatalf("unexpected native Goal edit (%+v): %+v, %v", operation, result, err)
		}
	}
	readback, err := Inspect(ctx, socketPath, root, threadID)
	if err != nil || readback.State != Observed || readback.Thread == nil || readback.Thread.Status != "idle" ||
		readback.Goal == nil || readback.Goal.Status != "paused" || readback.Goal.TokenBudget == nil ||
		*readback.Goal.TokenBudget != 120 || readback.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected final native Goal state %+v, %v", readback, err)
	}
	t.Logf("observed initial Goal, amendment, budget update and idempotent pause for native thread %s, idle, paused, budget 120, zero usage", threadID)
}

func goalEditReply(id int, threadID, objective, status, rawBudget string) string {
	return fmt.Sprintf(`{"id":%d,"result":{"goal":{"threadId":%q,"status":%q,"objective":%q,"tokenBudget":%s,"tokensUsed":0,"timeUsedSeconds":0}}}`, id, threadID, status, objective, rawBudget)
}
