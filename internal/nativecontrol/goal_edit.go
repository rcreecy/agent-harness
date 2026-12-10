package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxGoalObjectiveChars = 4000

// GoalEditResult reports consecutive runtime observations. Thread describes
// the session before the edit. Attempted means a Goal write may have reached
// the runtime and an uncertain result needs readback before another attempt.
type GoalEditResult struct {
	State     State        `json:"state"`
	Reason    string       `json:"reason,omitempty"`
	Attempted bool         `json:"attempted"`
	ThreadID  string       `json:"thread_id,omitempty"`
	Thread    *ThreadState `json:"thread,omitempty"`
	Goal      *GoalState   `json:"goal,omitempty"`
}

// SetPausedGoal changes only Goal state. The caller must scope and authorize
// the edit first. An empty objective and zero token budget leave both fields
// omitted, preserving the existing objective and budget when pausing it.
// Amendments require an inactive thread at readback. Pausing a Goal may leave
// an active turn running.
func SetPausedGoal(ctx context.Context, socketPath, workspace, threadID, objective string, tokenBudget int64) (GoalEditResult, error) {
	return editPausedGoal(ctx, socketPath, workspace, "", threadID, objective, tokenBudget)
}

// PauseManagedWriterGoal preserves the existing objective and budget and
// verifies the private profile on the connection that can perform the edit.
func PauseManagedWriterGoal(ctx context.Context, socketPath, workspace, profile, threadID string) (GoalEditResult, error) {
	if !cleanLocalPath(profile) || !directDirectory(profile) {
		return GoalEditResult{}, errors.New("managed Goal pause requires a direct private profile")
	}
	return editPausedGoal(ctx, socketPath, workspace, profile, threadID, "", 0)
}

func editPausedGoal(ctx context.Context, socketPath, workspace, profile, threadID, objective string, tokenBudget int64) (GoalEditResult, error) {
	if !uuidPattern.MatchString(threadID) {
		return GoalEditResult{}, errors.New("paused Goal edits require a thread UUID")
	}
	if !utf8.ValidString(objective) || utf8.RuneCountInString(objective) > maxGoalObjectiveChars ||
		(objective != "" && strings.TrimSpace(objective) == "") {
		return GoalEditResult{}, errors.New("Goal objective must be meaningful UTF-8 text of at most 4000 characters")
	}
	if tokenBudget < 0 {
		return GoalEditResult{}, errors.New("Goal token budget cannot be negative")
	}
	if !cleanLocalPath(socketPath) || !cleanLocalPath(workspace) {
		return GoalEditResult{}, errors.New("paused Goal edits require clean absolute local paths")
	}
	socketPath, workspace = filepath.Clean(socketPath), filepath.Clean(workspace)
	if !directDirectory(workspace) {
		return GoalEditResult{}, errors.New("Goal workspace must be a direct local directory")
	}
	if !directDirectory(filepath.Dir(socketPath)) {
		return GoalEditResult{State: Unknown, Reason: "control_socket_directory_unavailable"}, nil
	}
	info, err := os.Lstat(socketPath)
	if err != nil {
		return GoalEditResult{State: Unknown, Reason: "control_socket_unavailable"}, nil
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode()&os.ModeSymlink != 0 {
		return GoalEditResult{}, errors.New("control endpoint must be a direct local socket")
	}

	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socketPath)
	if err != nil {
		return GoalEditResult{State: Unknown, Reason: "control_socket_upgrade_unavailable"}, nil
	}
	defer conn.CloseNow()
	return setPausedGoal(ctx, newSocketRPC(ctx, conn), workspace, profile, threadID, objective, tokenBudget), nil
}

type goalEditSnapshot struct {
	state     *GoalState
	objective string
}

func setPausedGoal(ctx context.Context, client *rpcClient, workspace, profile, threadID, objective string, tokenBudget int64) GoalEditResult {
	result := GoalEditResult{State: Unknown}
	home, err := client.initialize()
	if err != nil {
		result.Reason = "initialization_unavailable"
		return result
	}
	if profile != "" && (!cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile)) {
		result.State, result.Reason = Mismatch, "workspace_write_profile_mismatch"
		return result
	}
	var read struct {
		Thread pausedThreadMetadata `json:"thread"`
	}
	if err := client.call("thread/read", map[string]any{"threadId": threadID, "includeTurns": false}, &read); err != nil {
		result.Reason = "thread_read_unavailable"
		return result
	}
	thread := read.Thread
	if !uuidPattern.MatchString(thread.ID) || !cleanLocalPath(thread.CWD) || thread.Ephemeral == nil ||
		!validThreadStatus(thread.Status.Type, thread.Status.ActiveFlags) ||
		(thread.Turns != nil && !bytes.Equal(bytes.TrimSpace(thread.Turns), []byte("[]"))) {
		result.Reason = "invalid_thread_binding_readback"
		return result
	}
	if !strings.EqualFold(thread.ID, threadID) || !thread.matchesWorkspace(workspace) || *thread.Ephemeral {
		result.State, result.Reason = Mismatch, "goal_edit_thread_binding_mismatch"
		return result
	}
	result.ThreadID = thread.ID
	result.Thread = &ThreadState{Status: thread.Status.Type, ActiveFlags: thread.Status.ActiveFlags}
	if (objective != "" || tokenBudget > 0) && thread.Status.Type != "idle" && thread.Status.Type != "notLoaded" {
		result.State, result.Reason = Mismatch, "amendment_requires_inactive_persistent_thread"
		return result
	}
	before, err := readGoalForEdit(client, thread.ID)
	if err != nil {
		return goalEditUnconfirmed(result, "initial_goal_state_unconfirmed", err)
	}
	if before.state == nil && objective == "" {
		result.State, result.Reason = Mismatch, "no_existing_goal_to_pause"
		return result
	}

	expectedObjective := objective
	if objective == "" {
		expectedObjective = before.objective
	}
	sameObjective := before.state != nil && before.objective == expectedObjective
	if sameObjective && before.state.Status == "paused" &&
		(tokenBudget == 0 || (before.state.TokenBudget != nil && *before.state.TokenBudget == tokenBudget)) {
		result.State, result.Goal = Observed, before.state
		return result
	}
	if ctx.Err() != nil {
		result.Reason = "goal_edit_cancelled_before_write"
		return result
	}

	params := map[string]any{"threadId": thread.ID, "status": "paused"}
	if !sameObjective {
		params["objective"] = objective
	}
	if tokenBudget > 0 {
		params["tokenBudget"] = tokenBudget
	}
	var reply struct {
		Goal json.RawMessage `json:"goal"`
	}
	result.Attempted = true
	if err := client.call("thread/goal/set", params, &reply); err != nil {
		result.Reason = "goal_write_unconfirmed"
		return result
	}
	written, err := decodeGoalForEdit(reply.Goal, thread.ID)
	if err != nil {
		return goalEditUnconfirmed(result, "goal_write_unconfirmed", err)
	}
	if written.state == nil || written.state.Status != "paused" || written.objective != expectedObjective ||
		(tokenBudget > 0 && (written.state.TokenBudget == nil || *written.state.TokenBudget != tokenBudget)) ||
		(tokenBudget == 0 && sameObjective && !sameGoalBudget(written.state.TokenBudget, before.state.TokenBudget)) {
		result.State, result.Reason = Mismatch, "paused_goal_write_mismatch"
		return result
	}
	observed, err := readGoalForEdit(client, thread.ID)
	if err != nil {
		return goalEditUnconfirmed(result, "goal_readback_unconfirmed", err)
	}
	if observed.state == nil || observed.state.Status != "paused" || observed.objective != expectedObjective ||
		!sameGoalBudget(observed.state.TokenBudget, written.state.TokenBudget) {
		result.State, result.Reason = Mismatch, "paused_goal_readback_mismatch"
		return result
	}
	result.State, result.Goal = Observed, observed.state
	return result
}

func readGoalForEdit(client *rpcClient, threadID string) (goalEditSnapshot, error) {
	var reply struct {
		Goal json.RawMessage `json:"goal"`
	}
	if err := client.call("thread/goal/get", map[string]string{"threadId": threadID}, &reply); err != nil {
		return goalEditSnapshot{}, err
	}
	return decodeGoalForEdit(reply.Goal, threadID)
}

func decodeGoalForEdit(raw json.RawMessage, threadID string) (goalEditSnapshot, error) {
	if isNull(raw) {
		return goalEditSnapshot{}, nil
	}
	state, err := decodeGoal(raw, threadID)
	if err != nil {
		return goalEditSnapshot{}, err
	}
	var fields struct {
		Objective string          `json:"objective"`
		Budget    json.RawMessage `json:"tokenBudget"`
	}
	if json.Unmarshal(raw, &fields) != nil || strings.TrimSpace(fields.Objective) == "" ||
		utf8.RuneCountInString(fields.Objective) > maxGoalObjectiveChars || fields.Budget == nil {
		return goalEditSnapshot{}, errors.New("incomplete Goal objective or budget")
	}
	return goalEditSnapshot{state: state, objective: fields.Objective}, nil
}

func goalEditUnconfirmed(result GoalEditResult, reason string, err error) GoalEditResult {
	if errors.Is(err, errGoalMismatch) {
		result.State, result.Reason = Mismatch, "goal_thread_id_mismatch"
		return result
	}
	result.Reason = reason
	return result
}

func sameGoalBudget(first, second *int64) bool {
	if first == nil || second == nil {
		return first == nil && second == nil
	}
	return *first == *second
}
