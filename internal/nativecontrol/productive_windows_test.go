//go:build windows

package nativecontrol

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const productiveSentinel = "AGENT_HARNESS_SIGNED_IN_OK"
const productivePrompt = "Reply exactly " + productiveSentinel + ". Do not call tools or make changes."
const productiveArtifact = "native-worker-fixture.txt"
const productiveArtifactText = "Agent Harness native worker fixture\n"

func TestSignedInFullFreshAckLoss(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_SIGNED_IN_TRANSPORT_LOSS") != "1" || os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS") != "1" {
		t.Skip("explicit signed-in and transport-loss qualification opt-ins required")
	}
	profile := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE")
	if err := validateProductiveProfile(profile); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(profile, "config.toml")
	before, err := os.ReadFile(configPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		after, readErr := os.ReadFile(configPath)
		if (err == nil) != (readErr == nil) || (readErr != nil && !errors.Is(readErr, os.ErrNotExist)) || string(before) != string(after) {
			t.Error("retained profile configuration changed during the isolated signed-in probe")
		}
	})
	testInstalledFreshTransportAcknowledgementLoss(t, true, false, profile)
}

// TestSignedInReviewer requires a separately authorized disposable Codex home
// already signed in through native ChatGPT login. It can submit one model turn.
func TestSignedInReviewer(t *testing.T) {
	profile := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE")
	if profile == "" {
		t.Skip("set AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE only for a disposable, authorized signed-in profile")
	}
	exe := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	if err := ValidateExecutable(exe); err != nil {
		t.Fatal("signed-in probe requires an explicit direct Codex executable")
	}
	if err := validateProductiveProfile(profile); err != nil {
		t.Fatal(err)
	}
	workspaceWrite := os.Getenv("AGENT_HARNESS_PRODUCTIVE_WORKSPACE_WRITE") == "1"
	workspaceQueue := os.Getenv("AGENT_HARNESS_PRODUCTIVE_WORKSPACE_QUEUE") == "1"
	contextProbe := os.Getenv("AGENT_HARNESS_NATIVE_CONTEXT_PROBE")
	if workspaceQueue && !workspaceWrite {
		t.Fatal("the queued worker probe requires workspace-write mode")
	}
	if contextProbe != "" && (workspaceWrite || (contextProbe != "baseline" && contextProbe != "no-skill-instructions" && contextProbe != "limited-tools")) {
		t.Fatal("context comparison requires one supported read-only probe variant")
	}
	root := t.TempDir()
	workspace, socketDir := filepath.Join(root, "repo"), filepath.Join(root, "s")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := makePrivateSocketDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, "a.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	args := []string{"app-server", "--listen", "unix://" + socket,
		"--disable", "apps", "--disable", "plugins", "--disable", "hooks",
		"-c", `cli_auth_credentials_store="file"`, "-c", `forced_login_method="chatgpt"`,
		"-c", `model_provider="openai"`, "-c", `web_search="disabled"`, "-c", `project_doc_max_bytes=0`}
	if contextProbe == "no-skill-instructions" || contextProbe == "limited-tools" {
		args = append(args, "-c", "skills.include_instructions=false")
	}
	if contextProbe == "limited-tools" {
		args = append(args, "--disable", "shell_tool", "--disable", "multi_agent_v2")
	}
	if workspaceWrite {
		args = append(args, "-c", `windows.sandbox="mxc"`, "-c", "sandbox_workspace_write.network_access=false",
			"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true")
	}
	process := exec.CommandContext(ctx, exe, args...)
	process.Dir = workspace
	process.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	process.Env = []string{"CODEX_HOME=" + profile, "APPDATA=" + root, "LOCALAPPDATA=" + root, "TEMP=" + root, "TMP=" + root}
	for _, name := range []string{"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATH", "PATHEXT"} {
		if value, ok := os.LookupEnv(name); ok {
			process.Env = append(process.Env, name+"="+value)
		}
	}
	if err := process.Start(); err != nil {
		t.Fatal("could not start the disposable Codex App Server")
	}
	defer func() {
		_ = process.Process.Kill()
		_ = process.Wait()
	}()
	for ready := time.Now().Add(5 * time.Second); ValidateControlSocket(socket) != nil; {
		if time.Now().After(ready) {
			t.Fatal("disposable App Server did not open its private Unix socket")
		}
		time.Sleep(25 * time.Millisecond)
	}
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		t.Fatal("disposable private socket did not upgrade")
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	probe := productiveTurnProbe{home: profile, workspaceWrite: workspaceWrite}
	receive := client.receive
	client.receive = func() ([]byte, error) {
		if probe.frames >= 256 {
			return nil, errors.New("signed-in probe frame limit reached")
		}
		frame, err := receive()
		if err != nil {
			return nil, err
		}
		probe.frames++
		return frame, probe.observe(frame)
	}
	workerProfile := ""
	if workspaceWrite {
		workerProfile = profile
	}
	provision := provisionPausedThread(ctx, client, workspace, workerProfile)
	if provision.State != Observed || !probe.homeConfirmed || provision.Goal == nil || provision.Goal.Status != "paused" {
		t.Fatalf("did not confirm the expected profile and paused worker provision (%s, %s)", provision.State, provision.Reason)
	}
	probe.thread = provision.ThreadID
	var account struct {
		Account *struct {
			Type string `json:"type"`
		} `json:"account"`
	}
	if err := client.call("account/read", map[string]bool{"refreshToken": false}, &account); err != nil ||
		account.Account == nil || account.Account.Type != "chatgpt" {
		t.Fatal("disposable profile did not confirm native ChatGPT sign-in")
	}
	t.Logf("observed native ChatGPT account type and paused worker thread %s (workspace-write=%t)", probe.thread, workspaceWrite)

	var acknowledgement struct {
		Turn productiveTurn `json:"turn"`
	}
	prompt := productivePrompt
	if workspaceWrite {
		prompt = "Use one apply_patch call to create " + productiveArtifact + " in the current workspace. Use the following exact patch. Do not use shell commands, request additional permissions, or touch any other path.\n" +
			"*** Begin Patch\n*** Add File: " + productiveArtifact + "\n+" + productiveArtifactText + "*** End Patch"
	}
	turnID := ""
	if workspaceQueue {
		checked, err := CheckWritableWorker(ctx, socket, workspace, profile, probe.thread)
		if err != nil || checked.State != Observed || checked.Thread == nil || checked.Thread.Status != "idle" {
			t.Fatalf("native pre-dispatch policy check failed (%s, %s, %v)", checked.State, checked.Reason, err)
		}
		t.Log("native pre-dispatch readback confirmed the exact paused worker under MXC workspace policy")
		queueCtx, stopQueue := context.WithTimeout(ctx, 15*time.Second)
		defer stopQueue()
		queue := exec.CommandContext(queueCtx, exe, "queue", "--thread", probe.thread, "--message", prompt, "--remote", "unix://"+socket, "--resume")
		queue.Env, queue.Dir = process.Env, workspace
		output, err := queue.CombinedOutput()
		if err != nil {
			t.Fatal("native queue invocation failed after one submission")
		}
		var receipt, thread string
		if _, err := fmt.Sscanf(strings.TrimSpace(string(output)), "Queued message %s for thread %s", &receipt, &thread); err != nil ||
			!uuidPattern.MatchString(receipt) || !strings.EqualFold(strings.TrimSuffix(thread, "."), probe.thread) {
			t.Fatal("native queue did not confirm a receipt for the exact worker")
		}
		t.Logf("native queue acknowledged %s for exact worker %s", receipt, probe.thread)
	} else {
		client.read = 0
		err = client.call("turn/start", map[string]any{
			"threadId": probe.thread, "effort": "low", "serviceTierForTurn": "default",
			"input": []map[string]any{{"type": "text", "text": prompt, "text_elements": []any{}}},
		}, &acknowledgement)
		if err != nil || !uuidPattern.MatchString(acknowledgement.Turn.ID) || acknowledgement.Turn.Status != "inProgress" {
			t.Fatalf("direct turn/start acknowledgement unconfirmed after one submission (%v)", err)
		}
		turnID = acknowledgement.Turn.ID
		t.Logf("direct turn/start acknowledged %s", turnID)
	}
	for probe.completed.ID == "" {
		if _, err := client.receive(); err != nil {
			t.Fatalf("terminal notification unavailable for the acknowledged turn (%s)", err)
		}
	}
	if workspaceQueue {
		turnID = probe.started.ID
	}
	if probe.started.ID != turnID || probe.started.Status != "inProgress" || probe.completed.ID != turnID || probe.completed.Status != "completed" {
		t.Fatalf("exact turn lifecycle did not complete (started match=%t, terminal match=%t, terminal status=%s)",
			probe.started.ID == turnID, probe.completed.ID == turnID, safeProductiveStatus(probe.completed.Status))
	}
	verifyProductiveReadback(t, client, workspace, probe.thread, turnID, workspaceWrite)
	if !workspaceWrite && os.Getenv("AGENT_HARNESS_REVIEW_REPAIR_QUIESCENCE_PROBE") == "1" {
		observed, err := InspectQuiescentWorker(ctx, socket, workspace, probe.thread)
		if err != nil || observed.State != Observed || observed.Turn == nil ||
			observed.Turn.ID != turnID || observed.Turn.Status != "completed" {
			t.Fatalf("completed reviewer did not pass quiescence readback: %+v, %v", observed, err)
		}
		t.Logf("quiescence confirmed completed reviewer turn %s with empty queue, terminals and related threads", turnID)
	}
	if probe.usage != nil && probe.usageTurn == turnID {
		t.Logf("observed exact-turn model usage totalTokens=%d inputTokens=%d outputTokens=%d",
			*probe.usage.Total, *probe.usage.Input, *probe.usage.Output)
	}
	if contextProbe != "" {
		if probe.usage == nil || probe.usageTurn != turnID || !probe.lastUsage.observed() ||
			probe.lastUsage.Cached == nil || probe.lastUsage.Reasoning == nil ||
			*probe.lastUsage.Cached < 0 || *probe.lastUsage.Cached > *probe.lastUsage.Input ||
			*probe.lastUsage.Reasoning < 0 || *probe.lastUsage.Reasoning > *probe.lastUsage.Output ||
			probe.contextWindow == nil || *probe.contextWindow <= 0 || probe.usageUpdates != 1 {
			t.Fatal("context comparison requires a single exact-turn usage event with cached and reasoning counts")
		}
		t.Logf("context variant=%s promptBytes=%d usageUpdates=%d requestInput=%d requestCached=%d requestOutput=%d requestReasoning=%d contextWindow=%d",
			contextProbe, len(prompt), probe.usageUpdates, *probe.lastUsage.Input, *probe.lastUsage.Cached,
			*probe.lastUsage.Output, *probe.lastUsage.Reasoning, *probe.contextWindow)
	}
	t.Logf("observed exact native turn start and completion for thread %s turn %s, Goal remained paused", probe.thread, turnID)
}

func validateProductiveProfile(profile string) error {
	home, err := os.UserHomeDir()
	if err != nil || !cleanLocalPath(profile) || !directDirectory(profile) {
		return errors.New("signed-in probe requires an explicit direct local profile and known default profile path")
	}
	ordinary := filepath.Join(home, ".codex")
	inside := func(parent, child string) bool {
		relative, err := filepath.Rel(parent, child)
		return err == nil && filepath.IsLocal(relative)
	}
	if inside(profile, ordinary) || inside(ordinary, profile) {
		return errors.New("signed-in probe profile must be separate from the ordinary Codex home")
	}
	for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
		if _, err := os.Lstat(filepath.Join(profile, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("signed-in probe profile must contain no global instructions")
		}
	}
	path := filepath.Join(profile, "config.toml")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > 2048 || !directLocalPath(path) {
		return errors.New("signed-in probe accepts only a direct bounded profile config")
	}
	config, err := os.ReadFile(path)
	if err != nil || len(config) > 2048 {
		return errors.New("signed-in probe cannot verify profile config")
	}
	allowed := map[string]string{
		"cli_auth_credentials_store": `"file"`, "forced_login_method": `"chatgpt"`,
		"approval_policy": `"on-request"`, "sandbox_mode": `"read-only"`,
		"features.apps": "false", "features.hooks": "false", "features.plugins": "false",
		"tui.screen_reader_detection_done": "true",
	}
	section := ""
	for _, line := range strings.Split(strings.TrimPrefix(string(config), "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
			continue
		case line == "[features]" && section == "":
			section = "features."
			continue
		case line == "[tui]" && (section == "" || section == "features."):
			section = "tui."
			continue
		}
		key, value, found := strings.Cut(line, "=")
		key, value = section+strings.TrimSpace(key), strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = `"` + value[1:len(value)-1] + `"`
		}
		if !found || allowed[key] == "" || value != allowed[key] {
			return errors.New("signed-in probe profile contains an unexpected config setting")
		}
		delete(allowed, key)
	}
	return nil
}

type productiveTurn struct {
	ID     string           `json:"id"`
	Status string           `json:"status"`
	Items  []productiveItem `json:"items"`
}

type productiveItem struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Status  string `json:"status"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
}

func (item productiveItem) inert() bool {
	return item.Type == "userMessage" || item.Type == "reasoning" || item.Type == "agentMessage"
}

type productiveUsage struct {
	Total     *int64 `json:"totalTokens"`
	Input     *int64 `json:"inputTokens"`
	Output    *int64 `json:"outputTokens"`
	Cached    *int64 `json:"cachedInputTokens"`
	Reasoning *int64 `json:"reasoningOutputTokens"`
}

func (usage *productiveUsage) observed() bool {
	return usage != nil && usage.Total != nil && *usage.Total > 0 && usage.Input != nil && *usage.Input >= 0 &&
		usage.Output != nil && *usage.Output >= 0
}

type productiveTurnProbe struct {
	home, thread       string
	homeConfirmed      bool
	frames             int
	turn               string
	started, completed productiveTurn
	usage              *productiveUsage
	lastUsage          *productiveUsage
	contextWindow      *int64
	usageUpdates       int
	usageTurn          string
	workspaceWrite     bool
}

func (probe *productiveTurnProbe) observe(frame []byte) error {
	var envelope struct {
		Method string          `json:"method"`
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Params json.RawMessage `json:"params"`
	}
	if json.Unmarshal(frame, &envelope) != nil {
		return errors.New("invalid signed-in probe frame")
	}
	if envelope.Method != "" && envelope.ID != nil {
		return errors.New("probe received a native server request and did not approve it")
	}
	if string(envelope.ID) == "1" {
		var identity struct {
			Home string `json:"codexHome"`
		}
		if json.Unmarshal(envelope.Result, &identity) != nil || !sameLocalPath(identity.Home, probe.home) {
			return errors.New("runtime profile differs from the disposable signed-in profile")
		}
		probe.homeConfirmed = true
	}
	switch envelope.Method {
	case "turn/started", "turn/completed", "item/started", "item/completed", "thread/tokenUsage/updated":
	default:
		return nil
	}
	var event struct {
		ThreadID string         `json:"threadId"`
		TurnID   string         `json:"turnId"`
		Turn     productiveTurn `json:"turn"`
		Item     productiveItem `json:"item"`
		Usage    struct {
			Total         *productiveUsage `json:"total"`
			Last          *productiveUsage `json:"last"`
			ContextWindow *int64           `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(envelope.Params, &event) != nil || probe.thread == "" || event.ThreadID != probe.thread {
		return errors.New("unexpected thread activity in the signed-in probe")
	}
	turn := event.TurnID
	if event.Turn.ID != "" {
		turn = event.Turn.ID
	}
	if !uuidPattern.MatchString(turn) || (probe.turn != "" && probe.turn != turn) {
		return errors.New("unexpected turn activity in the signed-in probe")
	}
	probe.turn = turn
	switch envelope.Method {
	case "turn/started":
		if probe.started.ID != "" || !uuidPattern.MatchString(event.Turn.ID) {
			return errors.New("probe observed an additional or invalid native turn start")
		}
		probe.started = event.Turn
	case "turn/completed":
		if probe.completed.ID != "" || !uuidPattern.MatchString(event.Turn.ID) {
			return errors.New("probe observed an additional or invalid native turn completion")
		}
		probe.completed = event.Turn
	case "item/started", "item/completed":
		if !event.Item.inert() && !(probe.workspaceWrite && event.Item.Type == "fileChange") {
			return errors.New("probe observed an unexpected native tool or workflow item")
		}
	case "thread/tokenUsage/updated":
		if event.Usage.Total.observed() {
			probe.usageTurn, probe.usage = event.TurnID, event.Usage.Total
			probe.lastUsage, probe.contextWindow = event.Usage.Last, event.Usage.ContextWindow
			probe.usageUpdates++
		}
	}
	return nil
}

func safeProductiveStatus(status string) string {
	switch status {
	case "inProgress", "completed", "failed", "interrupted":
		return status
	default:
		return "unavailable"
	}
}

func verifyProductiveReadback(t *testing.T, client *rpcClient, workspace, threadID, turnID string, workspaceWrite bool) {
	t.Helper()
	var persisted struct {
		Thread pausedThreadMetadata `json:"thread"`
	}
	client.read = 0
	if err := client.call("thread/read", map[string]any{"threadId": threadID, "includeTurns": true}, &persisted); err != nil {
		t.Fatalf("thread history readback unavailable (%s)", err)
	}
	thread := persisted.Thread
	var turns []productiveTurn
	if thread.ID != threadID || !thread.matchesWorkspace(workspace) || thread.Ephemeral == nil || *thread.Ephemeral ||
		json.Unmarshal(thread.Turns, &turns) != nil || len(turns) != 1 || turns[0].ID != turnID || turns[0].Status != "completed" {
		t.Fatal("readback did not confirm a single completed turn in the exact persistent reviewer thread")
	}
	var assistants, fileChanges int
	for _, item := range turns[0].Items {
		if workspaceWrite && item.Type == "fileChange" {
			path := ""
			if len(item.Changes) == 1 {
				path = item.Changes[0].Path
			}
			if item.Status != "completed" || (path != productiveArtifact && !sameLocalPath(filepath.Clean(path), filepath.Join(workspace, productiveArtifact))) {
				t.Fatal("native file change did not confirm the exact completed artifact path")
			}
			fileChanges++
			continue
		}
		if !item.inert() {
			t.Fatal("readback contained an unexpected native tool or workflow item")
		}
		if item.Type == "agentMessage" {
			assistants++
			if !workspaceWrite && item.Text != productiveSentinel {
				t.Fatal("agent message did not exactly match the sentinel")
			}
		}
	}
	if !workspaceWrite && assistants != 1 {
		t.Fatal("readback did not contain exactly one sentinel agent message")
	}
	if workspaceWrite {
		if entries, err := os.ReadDir(workspace); err != nil || len(entries) != 1 || entries[0].Name() != productiveArtifact || !entries[0].Type().IsRegular() {
			t.Fatal("workspace did not contain exactly the worker-produced regular artifact")
		}
		raw, err := os.ReadFile(filepath.Join(workspace, productiveArtifact))
		if fileChanges != 1 || err != nil || string(raw) != productiveArtifactText {
			t.Fatalf("native item and independent artifact readback did not verify the expected write (file changes=%d)", fileChanges)
		}
		t.Logf("workspace artifact %s persisted from one native file-change item, sha256=%x", productiveArtifact, sha256.Sum256(raw))
	}
	var goal struct {
		Goal json.RawMessage `json:"goal"`
	}
	client.read = 0
	if err := client.call("thread/goal/get", map[string]string{"threadId": threadID}, &goal); err != nil {
		t.Fatal("paused Goal readback unavailable after the turn")
	}
	state, err := decodeGoal(goal.Goal, threadID)
	if err != nil || state.Status != "paused" || state.TokenBudget == nil || *state.TokenBudget != provisionGoalBudget {
		t.Fatal("readback did not confirm the paused provision Goal after the turn")
	}
}
