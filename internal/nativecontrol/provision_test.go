package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProvisionPausedThreadRequiresExactReadback(t *testing.T) {
	workspace := t.TempDir()
	replies := provisionReplies(workspace)
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
	result := provisionPausedThread(context.Background(), client, workspace, false)
	if result.State != Observed || !result.Attempted || result.ThreadID != testThread ||
		result.Thread == nil || result.Thread.Status != "idle" || result.Thread.Ephemeral ||
		result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokenBudget == nil ||
		*result.Goal.TokenBudget != provisionGoalBudget || result.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected provisioning observation %+v", result)
	}
	var sequence []string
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
		sequence = append(sequence, request.Method)
		switch request.Method {
		case "thread/start":
			if request.Params["cwd"] != workspace || request.Params["sandbox"] != "read-only" ||
				request.Params["approvalPolicy"] != "on-request" || request.Params["approvalsReviewer"] != "user" ||
				request.Params["ephemeral"] != false {
				t.Fatalf("unexpected provisioning parameters %v", request.Params)
			}
		case "thread/goal/set":
			if request.Params["threadId"] != testThread || request.Params["status"] != "paused" ||
				request.Params["objective"] != provisionGoalObjective || request.Params["tokenBudget"] != float64(provisionGoalBudget) {
				t.Fatalf("unexpected Goal parameters %v", request.Params)
			}
		case "thread/read":
			if request.Params["threadId"] != testThread || request.Params["includeTurns"] != false {
				t.Fatalf("unexpected thread read parameters %v", request.Params)
			}
		}
	}
	expected := []string{"initialize", "initialized", "thread/start", "thread/goal/get", "thread/goal/set", "thread/read", "thread/goal/get"}
	if !slices.Equal(sequence, expected) {
		t.Fatalf("unexpected native calls %v", sequence)
	}
}

func TestProvisionPausedThreadStopsAtUncertainEffectOrMismatch(t *testing.T) {
	workspace := t.TempDir()
	cases := []struct {
		name     string
		at       int
		reply    string
		state    State
		attempt  bool
		id       string
		goalSent bool
	}{
		{"uninitialized", 0, `{"id":1,"error":{"code":-32600}}`, Unknown, false, "", false},
		{"lost start response", 1, "", Unknown, true, "", false},
		{"foreign workspace", 1, provisionStartReply(filepath.Join(workspace, "other")), Mismatch, true, "", false},
		{"invalid thread ID", 1, strings.ReplaceAll(provisionStartReply(workspace), testThread, "not-a-uuid"), Unknown, true, "", false},
		{"wrong approval policy", 1, strings.ReplaceAll(provisionStartReply(workspace), "on-request", "never"), Mismatch, true, testThread, false},
		{"occupied Goal", 2, provisionGoalReply(3), Mismatch, true, testThread, false},
		{"lost Goal response", 3, "", Unknown, true, testThread, true},
		{"resumed Goal", 3, strings.ReplaceAll(provisionGoalReply(4), `"paused"`, `"active"`), Mismatch, true, testThread, true},
		{"active readback", 4, strings.ReplaceAll(provisionReplies(workspace)[4], `"idle"`, `"active"`), Mismatch, true, testThread, true},
		{"changed paused objective", 5, strings.ReplaceAll(provisionGoalReply(6), provisionGoalObjective, "unrelated objective"), Mismatch, true, testThread, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			replies := provisionReplies(workspace)
			if tc.reply == "" {
				replies = replies[:tc.at]
			} else {
				replies[tc.at] = tc.reply
			}
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
			result := provisionPausedThread(context.Background(), client, workspace, false)
			if result.State != tc.state || result.Attempted != tc.attempt || result.ThreadID != tc.id ||
				result.Goal != nil || result.Reason == "" || strings.Contains(sent.String(), "turn/start") ||
				strings.Contains(sent.String(), "thread/goal/set") != tc.goalSent ||
				strings.Count(sent.String(), "thread/start") > 1 || strings.Count(sent.String(), "thread/goal/set") > 1 {
				t.Fatalf("unfenced result %+v, calls %s", result, sent.String())
			}
		})
	}
}

func TestProvisionPausedValidatesExplicitLocalInputs(t *testing.T) {
	workspace := t.TempDir()
	missingSocket := filepath.Join(workspace, "missing.sock")
	for _, workspace := range []string{"relative", filepath.Join(workspace, "absent")} {
		if result, err := ProvisionPaused(context.Background(), missingSocket, workspace); err == nil || result.Attempted {
			t.Fatalf("accepted invalid workspace %+v, %v", result, err)
		}
	}
	if result, err := ProvisionPaused(context.Background(), "relative.sock", workspace); err == nil || result.Attempted {
		t.Fatalf("accepted invalid endpoint %+v, %v", result, err)
	}
	if result, err := ProvisionPaused(context.Background(), missingSocket, workspace); err != nil ||
		result.State != Unknown || result.Attempted || result.ThreadID != "" {
		t.Fatalf("incorrect unavailable endpoint outcome %+v, %v", result, err)
	}
	if err := os.WriteFile(missingSocket, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if result, err := ProvisionPaused(context.Background(), missingSocket, workspace); err == nil || result.Attempted {
		t.Fatalf("accepted a regular file as a socket %+v, %v", result, err)
	}
}

func TestWorkspaceProvisionRejectsUnconfirmedWritePolicy(t *testing.T) {
	workspace := t.TempDir()
	for _, tc := range []struct {
		name    string
		ready   bool
		patch   string
		attempt bool
	}{
		{"backend unavailable", false, "", false},
		{"read-only downgrade", true, `"type":"readOnly"`, true},
		{"unknown roots", true, `"type":"workspaceWrite","networkAccess":false,"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, true},
		{"temp profile widened", true, `"type":"workspaceWrite","networkAccess":false,"writableRoots":[],"excludeTmpdirEnvVar":true`, true},
		{"network enabled", true, `"type":"workspaceWrite","writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true,"networkAccess":true`, true},
		{"network unreported", true, `"type":"workspaceWrite","writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, true},
		{"network null", true, `"type":"workspaceWrite","writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true,"networkAccess":null`, true},
		{"additional writable root", true, fmt.Sprintf(`"type":"workspaceWrite","networkAccess":false,"writableRoots":[%q],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, filepath.Dir(workspace)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := "notConfigured"
			if tc.ready {
				status = "ready"
			}
			start := strings.Replace(provisionStartReply(workspace), `"id":2`, `"id":3`, 1)
			start = strings.Replace(start, `"type":"readOnly"`, tc.patch, 1)
			replies := strings.Join([]string{initializeReply, fmt.Sprintf(`{"id":2,"result":{"status":%q}}`, status), start}, "\n")
			var sent bytes.Buffer
			result := provisionPausedThread(context.Background(), newRPCClient(strings.NewReader(replies), &sent), workspace, true)
			if result.State == Observed || result.Attempted != tc.attempt || strings.Contains(sent.String(), "thread/goal/set") ||
				strings.Contains(sent.String(), "thread/start") != tc.attempt {
				t.Fatalf("unexpected provisioning result %+v with calls %s", result, sent.String())
			}
		})
	}
}

func TestWorkspaceProvisionConfirmsExactPausedThread(t *testing.T) {
	workspace := t.TempDir()
	replies := provisionReplies(workspace)
	for i := len(replies) - 1; i > 0; i-- {
		replies[i] = strings.Replace(replies[i], fmt.Sprintf(`"id":%d`, i+1), fmt.Sprintf(`"id":%d`, i+2), 1)
	}
	replies[1] = strings.Replace(replies[1], `"type":"readOnly"`,
		`"type":"workspaceWrite","networkAccess":false,"writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, 1)
	replies = slices.Insert(replies, 1, `{"id":2,"result":{"status":"ready"}}`)
	var sent bytes.Buffer
	result := provisionPausedThread(context.Background(), newRPCClient(strings.NewReader(strings.Join(replies, "\n")), &sent), workspace, true)
	if result.State != Observed || result.ThreadID != testThread || result.Thread == nil || result.Thread.Status != "idle" ||
		result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokensUsed != 0 || !strings.Contains(sent.String(), `"sandbox":"workspace-write"`) {
		t.Fatalf("unexpected provisioning result %+v with calls %s", result, sent.String())
	}
}

func TestProvisionPausedThroughIsolatedSocket(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX") == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX for the isolated provisioning probe")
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
	result, err := ProvisionPaused(ctx, socketPath, root)
	if err != nil || result.State != Observed || !result.Attempted || !uuidPattern.MatchString(result.ThreadID) ||
		result.Thread == nil || result.Thread.Status != "idle" || result.Thread.Ephemeral ||
		result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected paused provisioning %+v, %v", result, err)
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := client.call("thread/list", map[string]any{"cwd": root, "limit": 10}, &list); err != nil ||
		len(list.Data) != 1 || !strings.EqualFold(list.Data[0].ID, result.ThreadID) {
		t.Fatalf("provisioned thread was not the only materialized workspace thread: %v, %v", list, err)
	}
	t.Logf("observed native thread %s, idle, persistent, paused Goal budget %d, zero usage", result.ThreadID, provisionGoalBudget)
}

func provisionReplies(workspace string) []string {
	return []string{
		initializeReply,
		provisionStartReply(workspace),
		`{"id":3,"result":{"goal":null}}`,
		provisionGoalReply(4),
		strings.Replace(threadReply(testThread, workspace, `"idle"`, "[]"), `"id":2`, `"id":5`, 1),
		provisionGoalReply(6),
	}
}

func provisionStartReply(workspace string) string {
	return fmt.Sprintf(`{"id":2,"result":{"cwd":%q,"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly"},"thread":{"id":%q,"cwd":%q,"ephemeral":false,"status":{"type":"idle"},"turns":[]}}}`, workspace, testThread, workspace)
}

func provisionGoalReply(id int) string {
	return fmt.Sprintf(`{"id":%d,"result":{"goal":{"threadId":%q,"objective":%q,"status":"paused","tokenBudget":%d,"tokensUsed":0,"timeUsedSeconds":0}}}`, id, testThread, provisionGoalObjective, provisionGoalBudget)
}
