// Package nativecontrol observes and controls exact native Codex targets
// through a supplied app-server socket. Binding and authority are established
// by the caller. Consecutive native reads are not an atomic snapshot.
package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"
)

const (
	maxFrameBytes = 128 << 10
	maxFrames     = 32
	maxPathBytes  = 4096
	inspectLimit  = 5 * time.Second
)

type State string

const (
	Observed State = "OBSERVED"
	Unknown  State = "UNKNOWN"
	Mismatch State = "MISMATCH"
)

// Inspection describes consecutive runtime observations. A nil Goal in an
// Observed result means the runtime explicitly reported no Goal.
type Inspection struct {
	State           State        `json:"state"`
	Reason          string       `json:"reason,omitempty"`
	Thread          *ThreadState `json:"thread,omitempty"`
	Goal            *GoalState   `json:"goal,omitempty"`
	Turn            *TurnState   `json:"latest_turn,omitempty"`
	TurnUnavailable bool         `json:"latest_turn_unavailable,omitempty"`
	WaitConfirmed   bool         `json:"native_wait_confirmed,omitempty"`

	archiveThreadNotLoaded bool
}

type ThreadState struct {
	Status      string   `json:"status"`
	ActiveFlags []string `json:"active_flags,omitempty"`
	Ephemeral   bool     `json:"ephemeral"`
}

type GoalState struct {
	Status          string `json:"status"`
	TokenBudget     *int64 `json:"token_budget,omitempty"`
	TokensUsed      int64  `json:"tokens_used"`
	TimeUsedSeconds int64  `json:"time_used_seconds"`
}

var uuidPattern = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$")

// ValidateExecutable checks an operator-supplied Codex executable path.
// It verifies path and file type without starting the executable.
func ValidateExecutable(path string) error {
	if !cleanLocalPath(path) {
		return errors.New("Codex executable requires a clean absolute local path")
	}
	path = filepath.Clean(path)
	if !directLocalPath(path) || (runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(path), ".exe")) {
		return errors.New("Codex executable must be a direct local file")
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0111 == 0) {
		return errors.New("Codex executable must be a regular executable file")
	}
	return nil
}

func ValidateControlSocket(path string) error {
	if !cleanLocalPath(path) || !directDirectory(filepath.Dir(path)) {
		return errors.New("control endpoint requires a direct local socket path")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("control endpoint must be an existing direct local socket")
	}
	return nil
}

// IsDirectLocalDirectory checks a clean path, local volume and resolved identity.
func IsDirectLocalDirectory(path string) bool {
	return cleanLocalPath(path) && directDirectory(path)
}

// Inspect connects to an explicitly supplied local Codex control socket.
// Input errors are returned separately from unavailable or mismatched native
// observations. Callers must establish authority to use this endpoint first.
func Inspect(ctx context.Context, socketPath, expectedWorkspace, knownThreadID string) (Inspection, error) {
	return inspect(ctx, socketPath, expectedWorkspace, knownThreadID, "", false, false)
}

// InspectWithTurn also attempts a bounded metadata-only read of the latest
// turn on a persistent thread. A failure leaves the prior observations intact.
func InspectWithTurn(ctx context.Context, socketPath, expectedWorkspace, knownThreadID string) (Inspection, error) {
	return inspect(ctx, socketPath, expectedWorkspace, knownThreadID, "", true, false)
}

// InspectProfileTurn verifies the private profile before reading thread or
// turn metadata from an existing native assignment.
func InspectProfileTurn(ctx context.Context, socketPath, expectedWorkspace, profile, knownThreadID string) (Inspection, error) {
	if !cleanLocalPath(profile) || !directDirectory(profile) {
		return Inspection{}, errors.New("native inspection requires a direct local private profile")
	}
	return inspect(ctx, socketPath, expectedWorkspace, knownThreadID, filepath.Clean(profile), true, false)
}

// InspectQuiescentWorker checks the terminal turn, queue, terminals and related
// threads. The caller must separately establish authority and fence dispatch.
func InspectQuiescentWorker(ctx context.Context, socketPath, expectedWorkspace, knownThreadID string) (Inspection, error) {
	return inspect(ctx, socketPath, expectedWorkspace, knownThreadID, "", false, true)
}

func inspect(ctx context.Context, socketPath, expectedWorkspace, knownThreadID, profile string, includeTurn, quiescent bool) (Inspection, error) {
	if !uuidPattern.MatchString(knownThreadID) {
		return Inspection{}, errors.New("native inspection requires a thread UUID")
	}
	for _, path := range []string{socketPath, expectedWorkspace} {
		if !cleanLocalPath(path) {
			return Inspection{}, errors.New("native inspection requires clean absolute local paths")
		}
	}
	socketPath, expectedWorkspace = filepath.Clean(socketPath), filepath.Clean(expectedWorkspace)
	if !directDirectory(expectedWorkspace) {
		return Inspection{}, errors.New("expected workspace must be a direct local directory")
	}
	if !directDirectory(filepath.Dir(socketPath)) {
		return Inspection{State: Unknown, Reason: "control_socket_directory_unavailable"}, nil
	}
	socketInfo, err := os.Lstat(socketPath)
	if err != nil {
		return Inspection{State: Unknown, Reason: "control_socket_unavailable"}, nil
	}
	if socketInfo.Mode()&os.ModeSocket == 0 || socketInfo.Mode()&os.ModeSymlink != 0 {
		return Inspection{}, errors.New("control endpoint must be a direct local socket")
	}

	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	result := inspectSocket(ctx, socketPath, expectedWorkspace, knownThreadID, profile, includeTurn, quiescent)
	if result.State == Unknown && ctx.Err() != nil {
		result.Reason = "inspection_deadline_or_cancellation"
	}
	return result, nil
}

func cleanLocalPath(path string) bool {
	if !utf8.ValidString(path) || len(path) > maxPathBytes || !filepath.IsAbs(path) ||
		filepath.Clean(path) != filepath.FromSlash(path) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return false
	}
	if runtime.GOOS != "windows" {
		return true
	}
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return false
	}
	for _, part := range strings.Split(filepath.FromSlash(path[len(volume):]), "\\") {
		if part != "" && (!filepath.IsLocal(part) || strings.TrimRight(part, ". ") != part) {
			return false
		}
	}
	return true
}

func sameLocalPath(first, second string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(first, second)
	}
	return first == second
}

func directDirectory(path string) bool {
	if !directLocalPath(path) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func inspectSocket(ctx context.Context, socketPath, workspace, threadID, profile string, includeTurn, quiescent bool) Inspection {
	conn, err := dialControlSocket(ctx, socketPath)
	if err != nil {
		return Inspection{State: Unknown, Reason: "control_socket_upgrade_unavailable"}
	}
	defer conn.CloseNow()
	return inspectConnected(newSocketRPC(ctx, conn), workspace, threadID, profile, includeTurn, quiescent)
}

func inspectConnected(client *rpcClient, workspace, threadID, profile string, includeTurn, quiescent bool) Inspection {
	home, err := client.initializeWithExperimental(quiescent)
	if err != nil {
		return Inspection{State: Unknown, Reason: "initialization_unavailable"}
	}
	if profile != "" && (!cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile)) {
		return Inspection{State: Mismatch, Reason: "native_profile_unconfirmed"}
	}
	if quiescent {
		return inspectQuiescentWorker(client, workspace, threadID)
	}
	result := inspectThread(client, workspace, threadID)
	if includeTurn && result.State == Observed && !result.Thread.Ephemeral {
		readLatestExecution(client, workspace, threadID, &result)
	}
	return result
}

func readLatestExecution(client *rpcClient, workspace, threadID string, result *Inspection) {
	turn, err := readLatestTurn(client, threadID)
	result.Turn, result.TurnUnavailable = turn, err != nil
	if result.Thread.Status != "active" || len(result.Thread.ActiveFlags) == 0 || err != nil || turn == nil || turn.Status != "inProgress" {
		return
	}
	metadata := inspectThreadMetadata(client, workspace, threadID)
	if metadata.State != Observed || metadata.Thread.Ephemeral || metadata.Thread.Status != "active" ||
		!slices.Equal(slices.Sorted(slices.Values(metadata.Thread.ActiveFlags)), slices.Sorted(slices.Values(result.Thread.ActiveFlags))) {
		return
	}
	latest, err := readLatestTurn(client, threadID)
	if err == nil && latest != nil && *latest == *turn {
		result.WaitConfirmed = true
	}
}

func dialControlSocket(ctx context.Context, socketPath string) (*websocket.Conn, error) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 16 << 10,
	}
	defer transport.CloseIdleConnections()
	httpClient := &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("native control socket redirects are disabled")
		},
	}
	// The URL supplies the HTTP Upgrade request target and Host header only.
	// DialContext opens the exact Unix endpoint and has no proxy or TCP path.
	conn, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{
		HTTPClient:      httpClient,
		CompressionMode: websocket.CompressionDisabled,
	})
	return conn, err
}

func newSocketRPC(ctx context.Context, conn *websocket.Conn) *rpcClient {
	conn.SetReadLimit(maxFrameBytes)
	return &rpcClient{
		send: func(message any) error {
			data, err := json.Marshal(message)
			if err != nil {
				return err
			}
			return conn.Write(ctx, websocket.MessageText, data)
		},
		receive: func() ([]byte, error) {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return nil, err
			}
			if kind != websocket.MessageText {
				return nil, errors.New("native control socket returned a non-text message")
			}
			return data, nil
		},
	}
}

type rpcClient struct {
	send       func(any) error
	receive    func() ([]byte, error)
	read       int
	request    int
	frameLimit int
}

func (c *rpcClient) initialize() (string, error) {
	return c.initializeWithExperimental(false)
}

func (c *rpcClient) initializeWithExperimental(experimental bool) (string, error) {
	var initialized struct {
		UserAgent string `json:"userAgent"`
		CodexHome string `json:"codexHome"`
	}
	err := c.call("initialize", map[string]any{
		"clientInfo":   map[string]string{"name": "agent_harness_native_inspect", "version": "0.1.0"},
		"capabilities": map[string]bool{"experimentalApi": experimental},
	}, &initialized)
	if err != nil {
		return "", err
	}
	if initialized.UserAgent == "" {
		return "", errors.New("native handshake omitted its user agent")
	}
	return initialized.CodexHome, c.send(map[string]string{"method": "initialized"})
}

func (c *rpcClient) call(method string, params any, dst any) error {
	c.request++
	if err := c.send(map[string]any{"id": c.request, "method": method, "params": params}); err != nil {
		return err
	}
	limit := c.frameLimit
	if limit == 0 {
		limit = maxFrames
	}
	for c.read < limit {
		frame, err := c.receive()
		if err != nil {
			return err
		}
		c.read++
		var envelope struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		if len(frame) > maxFrameBytes || json.Unmarshal(frame, &envelope) != nil ||
			(envelope.JSONRPC != "" && envelope.JSONRPC != "2.0") {
			return errors.New("invalid native RPC frame")
		}
		if envelope.Method != "" {
			if envelope.ID != nil || envelope.Result != nil || envelope.Error != nil {
				return errors.New("native control client received a server request")
			}
			continue
		}
		var id int
		if json.Unmarshal(envelope.ID, &id) != nil || id != c.request {
			return errors.New("uncorrelated native RPC reply")
		}
		if envelope.Error != nil {
			// Recognize only the installed runtime boundaries used for
			// recovery. Other server errors remain opaque.
			if envelope.Result == nil && method == "thread/backgroundTerminals/list" && isArchiveThreadNotLoaded(envelope.Error) {
				return errArchiveThreadNotLoaded
			}
			if envelope.Result == nil && method == "thread/turns/list" {
				if args, ok := params.(map[string]any); ok {
					if threadID, ok := args["threadId"].(string); ok && isUnmaterializedTurnList(envelope.Error, threadID) {
						return errUnmaterializedTurnList
					}
				}
			}
			return errors.New("native RPC operation unavailable")
		}
		if envelope.Result == nil || isNull(envelope.Result) {
			return errors.New("native RPC operation unavailable")
		}
		if json.Unmarshal(envelope.Result, dst) != nil {
			return errors.New("invalid native RPC result")
		}
		return nil
	}
	return errors.New("native RPC frames exhausted")
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func inspectThread(client *rpcClient, workspace, threadID string) Inspection {
	result := inspectThreadMetadata(client, workspace, threadID)
	if result.State != Observed {
		return result
	}
	result.State, result.Reason = Unknown, "goal_read_unavailable"
	var goalReply struct {
		Goal json.RawMessage `json:"goal"`
	}
	if err := client.call("thread/goal/get", map[string]string{"threadId": threadID}, &goalReply); err != nil || goalReply.Goal == nil {
		return result
	}
	if isNull(goalReply.Goal) {
		result.State, result.Reason = Observed, ""
		return result
	}
	goal, err := decodeGoal(goalReply.Goal, threadID)
	if errors.Is(err, errGoalMismatch) {
		result.State, result.Reason = Mismatch, "goal_thread_id_mismatch"
		return result
	}
	if err != nil {
		result.Reason = "invalid_goal_metadata"
		return result
	}
	result.State, result.Reason, result.Goal = Observed, "", goal
	return result
}

func inspectThreadMetadata(client *rpcClient, workspace, threadID string) Inspection {
	var read struct {
		Thread struct {
			ID        string          `json:"id"`
			CWD       string          `json:"cwd"`
			Ephemeral *bool           `json:"ephemeral"`
			Turns     json.RawMessage `json:"turns"`
			Status    struct {
				Type        string   `json:"type"`
				ActiveFlags []string `json:"activeFlags"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := client.call("thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &read); err != nil {
		return Inspection{State: Unknown, Reason: "thread_read_unavailable"}
	}
	thread := read.Thread
	if !uuidPattern.MatchString(thread.ID) {
		return Inspection{State: Unknown, Reason: "invalid_thread_binding_readback"}
	}
	if !strings.EqualFold(thread.ID, threadID) {
		return Inspection{State: Mismatch, Reason: "thread_id_mismatch"}
	}
	if !cleanLocalPath(thread.CWD) {
		return Inspection{State: Unknown, Reason: "invalid_thread_binding_readback"}
	}
	// The configured workspace has already been resolved and checked. Refuse
	// path aliases returned by the daemon instead of probing unrelated paths.
	if !sameLocalPath(filepath.Clean(thread.CWD), workspace) {
		return Inspection{State: Mismatch, Reason: "thread_workspace_mismatch"}
	}
	if (thread.Turns != nil && !bytes.Equal(bytes.TrimSpace(thread.Turns), []byte("[]"))) ||
		thread.Ephemeral == nil || !validThreadStatus(thread.Status.Type, thread.Status.ActiveFlags) {
		return Inspection{State: Unknown, Reason: "invalid_thread_metadata"}
	}
	return Inspection{
		State:  Observed,
		Thread: &ThreadState{Status: thread.Status.Type, ActiveFlags: thread.Status.ActiveFlags, Ephemeral: *thread.Ephemeral},
	}
}

func validThreadStatus(status string, flags []string) bool {
	switch status {
	case "notLoaded", "idle", "systemError":
		return len(flags) == 0
	case "active":
		if len(flags) > 2 {
			return false
		}
		for _, flag := range flags {
			if flag != "waitingOnApproval" && flag != "waitingOnUserInput" {
				return false
			}
		}
		return true
	default:
		return false
	}
}

var errGoalMismatch = errors.New("Goal belongs to another thread")

func decodeGoal(raw json.RawMessage, threadID string) (*GoalState, error) {
	var goal struct {
		ThreadID        string `json:"threadId"`
		Status          string `json:"status"`
		TokenBudget     *int64 `json:"tokenBudget"`
		TokensUsed      *int64 `json:"tokensUsed"`
		TimeUsedSeconds *int64 `json:"timeUsedSeconds"`
	}
	if json.Unmarshal(raw, &goal) != nil || !uuidPattern.MatchString(goal.ThreadID) {
		return nil, errors.New("invalid native Goal binding")
	}
	if !strings.EqualFold(goal.ThreadID, threadID) {
		return nil, errGoalMismatch
	}
	if goal.TokensUsed == nil || *goal.TokensUsed < 0 || goal.TimeUsedSeconds == nil || *goal.TimeUsedSeconds < 0 ||
		(goal.TokenBudget != nil && *goal.TokenBudget < 1) {
		return nil, errors.New("invalid native Goal accounting")
	}
	switch goal.Status {
	case "active", "paused", "blocked", "usageLimited", "budgetLimited", "complete":
		return &GoalState{Status: goal.Status, TokenBudget: goal.TokenBudget, TokensUsed: *goal.TokensUsed, TimeUsedSeconds: *goal.TimeUsedSeconds}, nil
	default:
		return nil, errors.New("unrecognized native Goal status")
	}
}
