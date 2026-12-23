package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
)

func TestFreshThreadRuntimeMustMatchBeforeAndAfterAllocation(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	required := core.ProfileRuntime{Provider: "openai", Model: "fixture-model", ReasoningEffort: "low"}
	replies := workspaceProbeReplies(profile, "mxc", "ready")
	replies[1] = `{"id":2,"result":{"config":{"windows":{"sandbox":"mxc"},"model_provider":"openai","model":"fixture-model","model_reasoning_effort":"high"}}}`
	var sent bytes.Buffer
	run := func() ProvisionResult {
		sent.Reset()
		client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
		return startThreadWithPolicy(context.Background(), client, workspace, profile, false, true, required, nil, nil)
	}
	if result := run(); result.State != Mismatch || result.Attempted ||
		result.Reason != "delegated_runtime_does_not_match_profile_requirements" || strings.Contains(sent.String(), "thread/start") {
		t.Fatalf("mismatched delegated runtime reached allocation: %+v", result)
	}
	replies[1] = strings.Replace(replies[1], `"high"`, `"low"`, 1)
	start := strings.Replace(provisionStartReply(workspace), `"id":2`, `"id":4`, 1)
	start = strings.Replace(start, `"result":{`, `"result":{"model":"fixture-model","modelProvider":"openai","reasoningEffort":"high",`, 1)
	replies = append(replies, start, `{"id":5,"result":{"goal":null}}`)
	result := run()
	if result.State != Mismatch || !result.Attempted || result.ThreadID != testThread ||
		result.Reason != "observed_runtime_does_not_match_profile_requirements" || result.Runtime == nil ||
		result.Runtime.ReasoningEffort != "high" || strings.Contains(sent.String(), "turn/start") {
		t.Fatalf("mismatched observed runtime escaped the allocation fence: %+v", result)
	}
}

func TestProvisionStopsBeforeGoalWhenIdentityCheckpointFails(t *testing.T) {
	workspace := t.TempDir()
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(strings.Join(provisionReplies(workspace), "\n")+"\n"), &sent)
	var recorded string
	result := provisionPausedThreadWithPolicy(context.Background(), client, workspace, "", false, func(id string) error {
		recorded = id
		return errors.New("fixture checkpoint failure")
	}, nil)
	if recorded != testThread || result.State != Unknown || !result.Attempted || result.ThreadID != testThread ||
		result.Reason != "native_thread_identity_checkpoint_unconfirmed" || strings.Contains(sent.String(), "thread/goal/") {
		t.Fatalf("native allocation escaped the checkpoint: %+v", result)
	}
}

func TestProvisionPausedThreadRequiresExactReadback(t *testing.T) {
	workspace := t.TempDir()
	replies := provisionReplies(workspace)
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
	result := provisionPausedThread(context.Background(), client, workspace, "")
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
			result := provisionPausedThread(context.Background(), client, workspace, "")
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
	profile := t.TempDir()
	for _, tc := range []struct {
		name    string
		home    string
		backend string
		ready   bool
		patch   string
		attempt bool
	}{
		{"different profile", filepath.Dir(profile), "mxc", true, "", false},
		{"different backend", profile, "unelevated", true, "", false},
		{"backend unavailable", profile, "mxc", false, "", false},
		{"read-only downgrade", profile, "mxc", true, `"type":"readOnly"`, true},
		{"unknown roots", profile, "mxc", true, `"type":"workspaceWrite","networkAccess":false,"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, true},
		{"temp profile widened", profile, "mxc", true, `"type":"workspaceWrite","networkAccess":false,"writableRoots":[],"excludeTmpdirEnvVar":true`, true},
		{"network enabled", profile, "mxc", true, `"type":"workspaceWrite","writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true,"networkAccess":true`, true},
		{"network unreported", profile, "mxc", true, `"type":"workspaceWrite","writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, true},
		{"network null", profile, "mxc", true, `"type":"workspaceWrite","writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true,"networkAccess":null`, true},
		{"additional writable root", profile, "mxc", true, fmt.Sprintf(`"type":"workspaceWrite","networkAccess":false,"writableRoots":[%q],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, filepath.Dir(workspace)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := "notConfigured"
			if tc.ready {
				status = "ready"
			}
			start := strings.Replace(provisionStartReply(workspace), `"id":2`, `"id":4`, 1)
			start = strings.Replace(start, `"type":"readOnly"`, tc.patch, 1)
			replies := strings.Join(append(workspaceProbeReplies(tc.home, tc.backend, status), start), "\n")
			var sent bytes.Buffer
			result := provisionPausedThread(context.Background(), newRPCClient(strings.NewReader(replies), &sent), workspace, profile)
			if result.State == Observed || result.Attempted != tc.attempt || strings.Contains(sent.String(), "thread/goal/set") ||
				strings.Contains(sent.String(), "thread/start") != tc.attempt {
				t.Fatalf("unexpected provisioning result %+v with calls %s", result, sent.String())
			}
		})
	}
}

func TestWorkspaceProvisionConfirmsExactPausedThread(t *testing.T) {
	workspace := t.TempDir()
	profile := t.TempDir()
	replies := provisionReplies(workspace)
	for i := len(replies) - 1; i > 0; i-- {
		replies[i] = strings.Replace(replies[i], fmt.Sprintf(`"id":%d`, i+1), fmt.Sprintf(`"id":%d`, i+3), 1)
	}
	replies[1] = strings.Replace(replies[1], `"type":"readOnly"`,
		`"type":"workspaceWrite","networkAccess":false,"writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, 1)
	replies = append(workspaceProbeReplies(profile, "mxc", "ready"), replies[1:]...)
	var sent bytes.Buffer
	result := provisionPausedThread(context.Background(), newRPCClient(strings.NewReader(strings.Join(replies, "\n")), &sent), workspace, profile)
	if result.State != Observed || result.ThreadID != testThread || result.Thread == nil || result.Thread.Status != "idle" ||
		result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokensUsed != 0 || !strings.Contains(sent.String(), `"sandbox":"workspace-write"`) {
		t.Fatalf("unexpected provisioning result %+v with calls %s", result, sent.String())
	}
}

func workspaceProbeReplies(home, backend, readiness string) []string {
	return []string{
		fmt.Sprintf(`{"id":1,"result":{"userAgent":"fixture","codexHome":%q}}`, home),
		fmt.Sprintf(`{"id":2,"result":{"config":{"windows":{"sandbox":%q}}}}`, backend),
		fmt.Sprintf(`{"id":3,"result":{"status":%q}}`, readiness),
	}
}

func TestCheckWritableWorkerRequiresStableNativePolicyAndTurn(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	thread := func(id int) string {
		return strings.Replace(threadReply(testThread, workspace, `"idle"`, "[]"), `"id":2`, fmt.Sprintf(`"id":%d`, id), 1)
	}
	const emptyHistory = `{"id":6,"result":{"data":[]}}`
	const emptyReadback = `{"id":10,"result":{"data":[]}}`
	started := strings.Replace(provisionStartReply(workspace), `"id":2`, `"id":7`, 1)
	workspaceReply := strings.Replace(started, `"type":"readOnly"`,
		`"type":"workspaceWrite","networkAccess":false,"writableRoots":[],"excludeTmpdirEnvVar":true,"excludeSlashTmp":true`, 1)
	for _, tc := range []struct {
		name   string
		before string
		resume string
		after  string
		want   State
	}{
		{"idle with stable paused goal", emptyHistory, workspaceReply, emptyReadback, Observed},
		{"in progress before resume", fmt.Sprintf(`{"id":6,"result":{"data":[{"id":%q,"status":"inProgress","items":[]}]}}`, testTurn), workspaceReply, emptyReadback, Mismatch},
		{"different thread resumed", emptyHistory, strings.Replace(workspaceReply, testThread, anotherThread, 1), emptyReadback, Mismatch},
		{"resumed with different sandbox", emptyHistory, started, emptyReadback, Mismatch},
		{"turn changed during resume", emptyHistory, workspaceReply, fmt.Sprintf(`{"id":10,"result":{"data":[{"id":%q,"status":"completed","items":[]}]}}`, testTurn), Mismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := append(workspaceProbeReplies(profile, "mxc", "ready"), thread(4), provisionGoalReply(5), tc.before,
				tc.resume, thread(8), provisionGoalReply(9), tc.after)
			var sent bytes.Buffer
			found := checkWritableWorker(newRPCClient(strings.NewReader(strings.Join(replies, "\n")), &sent), workspace, profile, testThread)
			if found.State != tc.want || strings.Contains(sent.String(), "turn/start") || strings.Contains(sent.String(), "thread/goal/set") ||
				(strings.Contains(sent.String(), "thread/resume") != (tc.before == emptyHistory)) {
				t.Fatalf("unexpected inspection %+v with calls %s", found, sent.String())
			}
		})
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
	workspaceWrite := os.Getenv("AGENT_HARNESS_NATIVE_MXC_TEST") == "1"
	if workspaceWrite {
		cmd.Args = append(cmd.Args, "-c", `windows.sandbox="mxc"`, "-c", "sandbox_workspace_write.network_access=false",
			"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true")
	}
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
	var result ProvisionResult
	workspace := root
	if workspaceWrite {
		workspace = filepath.Join(root, "worker")
		if err := os.Mkdir(workspace, 0700); err != nil {
			t.Fatal(err)
		}
		if result, err := ProvisionPausedWritable(ctx, socketPath, root, home); err == nil || result.Attempted {
			t.Fatalf("writable provisioning accepted a profile/socket below its work directory: %+v, %v", result, err)
		}
		result, err = ProvisionPausedWritable(ctx, socketPath, workspace, home)
	} else {
		result, err = ProvisionPaused(ctx, socketPath, root)
	}
	if err != nil || result.State != Observed || !result.Attempted || !uuidPattern.MatchString(result.ThreadID) ||
		result.Thread == nil || result.Thread.Status != "idle" || result.Thread.Ephemeral ||
		result.Goal == nil || result.Goal.Status != "paused" || result.Goal.TokensUsed != 0 {
		t.Fatalf("unexpected paused provisioning %+v, %v", result, err)
	}
	if workspaceWrite {
		checked, err := CheckWritableWorker(ctx, socketPath, workspace, home, result.ThreadID)
		if err != nil || checked.State != Observed || checked.Thread.Status != "idle" || checked.Goal.TokensUsed != 0 {
			t.Fatalf("writable worker readback = %+v, %v", checked, err)
		}
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := client.call("thread/list", map[string]any{"cwd": workspace, "limit": 10}, &list); err != nil ||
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
