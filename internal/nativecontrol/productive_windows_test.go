//go:build windows

package nativecontrol

import (
	"context"
	"encoding/json"
	"errors"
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
	process := exec.CommandContext(ctx, exe, "app-server", "--listen", "unix://"+socket,
		"--disable", "apps", "--disable", "plugins", "--disable", "hooks",
		"-c", `cli_auth_credentials_store="file"`, "-c", `forced_login_method="chatgpt"`,
		"-c", `model_provider="openai"`, "-c", `web_search="disabled"`, "-c", `project_doc_max_bytes=0`)
	process.Dir = workspace
	process.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	process.Env = []string{"CODEX_HOME=" + profile, "APPDATA=" + root, "LOCALAPPDATA=" + root, "TEMP=" + root, "TMP=" + root}
	for _, name := range []string{"SYSTEMROOT", "WINDIR", "COMSPEC", "PATH", "PATHEXT"} {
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
	probe := productiveTurnProbe{home: profile}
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
	provision := provisionPausedThread(ctx, client, workspace)
	if provision.State != Observed || !probe.homeConfirmed || provision.Goal == nil || provision.Goal.Status != "paused" {
		t.Fatalf("did not confirm the expected profile and paused reviewer provision (%s, %s)", provision.State, provision.Reason)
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
	t.Logf("observed native ChatGPT account type and paused read-only reviewer thread %s", probe.thread)

	var acknowledgement struct {
		Turn productiveTurn `json:"turn"`
	}
	client.read = 0
	err = client.call("turn/start", map[string]any{
		"threadId": probe.thread, "effort": "low", "serviceTierForTurn": "default",
		"input": []map[string]any{{"type": "text", "text": productivePrompt, "text_elements": []any{}}},
	}, &acknowledgement)
	if err != nil || !uuidPattern.MatchString(acknowledgement.Turn.ID) || acknowledgement.Turn.Status != "inProgress" {
		t.Fatalf("direct turn/start acknowledgement unconfirmed after one submission (%v)", err)
	}
	turnID := acknowledgement.Turn.ID
	t.Logf("direct turn/start acknowledgement for %s, queue path not exercised", turnID)
	for probe.completed.ID == "" {
		if _, err := client.receive(); err != nil {
			t.Fatalf("terminal notification unavailable for the acknowledged turn (%s)", err)
		}
	}
	if probe.started.ID != turnID || probe.started.Status != "inProgress" || probe.completed.ID != turnID || probe.completed.Status != "completed" {
		t.Fatalf("exact turn lifecycle did not complete (started match=%t, terminal match=%t, terminal status=%s)",
			probe.started.ID == turnID, probe.completed.ID == turnID, safeProductiveStatus(probe.completed.Status))
	}
	verifyProductiveReadback(t, client, workspace, probe.thread, turnID)
	if probe.usage != nil && probe.usageTurn == turnID {
		t.Logf("observed exact-turn model usage totalTokens=%d inputTokens=%d outputTokens=%d",
			*probe.usage.Total, *probe.usage.Input, *probe.usage.Output)
	}
	t.Logf("observed turn/started and turn/completed for thread %s turn %s, persisted exact sentinel %s, no tool items, Goal remained paused",
		probe.thread, turnID, productiveSentinel)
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
	Type string `json:"type"`
	Text string `json:"text"`
}

func (item productiveItem) inert() bool {
	return item.Type == "userMessage" || item.Type == "reasoning" || item.Type == "agentMessage"
}

type productiveUsage struct {
	Total  *int64 `json:"totalTokens"`
	Input  *int64 `json:"inputTokens"`
	Output *int64 `json:"outputTokens"`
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
	usageTurn          string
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
			Total *productiveUsage `json:"total"`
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
		if !event.Item.inert() {
			return errors.New("probe observed an unexpected native tool or workflow item")
		}
	case "thread/tokenUsage/updated":
		if event.Usage.Total.observed() {
			probe.usageTurn, probe.usage = event.TurnID, event.Usage.Total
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

func verifyProductiveReadback(t *testing.T, client *rpcClient, workspace, threadID, turnID string) {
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
	var assistants int
	for _, item := range turns[0].Items {
		if !item.inert() {
			t.Fatal("readback contained an unexpected native tool or workflow item")
		}
		if item.Type == "agentMessage" {
			assistants++
			if item.Text != productiveSentinel {
				t.Fatal("agent message did not exactly match the sentinel")
			}
		}
	}
	if assistants != 1 {
		t.Fatal("readback did not contain exactly one sentinel agent message")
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
