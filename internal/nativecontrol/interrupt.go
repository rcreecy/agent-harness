package nativecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type TurnState struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// InterruptResult reports only a native turn observation. Attempted means the
// write may have reached Codex, even if its acknowledgement was lost.
type InterruptResult struct {
	State      State  `json:"state"`
	Reason     string `json:"reason,omitempty"`
	Attempted  bool   `json:"attempted"`
	ThreadID   string `json:"thread_id"`
	TurnID     string `json:"turn_id"`
	TurnStatus string `json:"turn_status,omitempty"`
}

func InterruptTurn(ctx context.Context, socketPath, workspace, threadID, turnID string) (InterruptResult, error) {
	return interruptAtSocket(ctx, socketPath, workspace, "", threadID, turnID)
}

// InterruptWritableTurn verifies the private profile on the same connection
// that can issue the interruption. The operation leaves the Goal unchanged.
func InterruptWritableTurn(ctx context.Context, socketPath, workspace, profile, threadID, turnID string) (InterruptResult, error) {
	if !validTurnIdentifier(threadID) || !validTurnIdentifier(turnID) {
		return InterruptResult{}, errors.New("native interruption requires exact thread and turn UUIDs")
	}
	if err := validateWritablePaths(socketPath, workspace, profile); err != nil {
		return InterruptResult{State: Mismatch, Reason: "workspace_write_paths_unavailable", ThreadID: threadID, TurnID: turnID}, nil
	}
	return interruptAtSocket(ctx, socketPath, workspace, filepath.Clean(profile), threadID, turnID)
}

func interruptAtSocket(ctx context.Context, socketPath, workspace, profile, threadID, turnID string) (InterruptResult, error) {
	if !validTurnIdentifier(threadID) || !validTurnIdentifier(turnID) {
		return InterruptResult{}, errors.New("native interruption requires exact thread and turn UUIDs")
	}
	if !cleanLocalPath(socketPath) || !cleanLocalPath(workspace) || !directDirectory(workspace) {
		return InterruptResult{}, errors.New("native interruption requires a direct local workspace and socket path")
	}
	socketPath, workspace = filepath.Clean(socketPath), filepath.Clean(workspace)
	result := InterruptResult{State: Unknown, ThreadID: threadID, TurnID: turnID}
	if !directDirectory(filepath.Dir(socketPath)) {
		result.Reason = "control_socket_directory_unavailable"
		return result, nil
	}
	info, err := os.Lstat(socketPath)
	if err != nil {
		result.Reason = "control_socket_unavailable"
		return result, nil
	}
	if info.Mode()&os.ModeSocket == 0 || info.Mode()&os.ModeSymlink != 0 {
		return InterruptResult{}, errors.New("control endpoint must be a direct local socket")
	}

	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socketPath)
	if err != nil {
		result.Reason = "control_socket_upgrade_unavailable"
		return result, nil
	}
	defer conn.CloseNow()
	return interruptTurn(ctx, newSocketRPC(ctx, conn), workspace, profile, result), nil
}

func interruptTurn(ctx context.Context, client *rpcClient, workspace, profile string, result InterruptResult) InterruptResult {
	home, err := client.initialize()
	if err != nil {
		result.Reason = "initialization_unavailable"
		return result
	}
	if profile != "" && (!cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile)) {
		result.State, result.Reason = Mismatch, "workspace_write_profile_mismatch"
		return result
	}
	before := inspectThread(client, workspace, result.ThreadID)
	if before.State != Observed {
		result.State, result.Reason = before.State, before.Reason
		return result
	}
	if before.Thread.Ephemeral || before.Thread.Status != "active" {
		result.State, result.Reason = Mismatch, "interrupt_requires_active_persistent_thread"
		return result
	}
	if before.Goal != nil && before.Goal.Status != "paused" {
		result.State, result.Reason = Mismatch, "interrupt_requires_paused_or_absent_goal"
		return result
	}
	turn, err := readLatestTurn(client, result.ThreadID)
	if err != nil {
		result.Reason = "latest_turn_unconfirmed"
		return result
	}
	if turn == nil || !strings.EqualFold(turn.ID, result.TurnID) || turn.Status != "inProgress" {
		result.State, result.Reason = Mismatch, "expected_turn_is_not_active"
		return result
	}
	if ctx.Err() != nil {
		result.Reason = "interrupt_cancelled_before_write"
		return result
	}
	var ack map[string]json.RawMessage
	result.Attempted = true
	if err := client.call("turn/interrupt", map[string]string{"threadId": result.ThreadID, "turnId": turn.ID}, &ack); err != nil || len(ack) != 0 {
		result.Reason = "interrupt_write_unconfirmed"
		return result
	}
	result.Reason = "interrupt_terminal_turn_unconfirmed"
	// Acknowledgement and terminal history can arrive separately. Re-read
	// only the latest metadata, and never repeat the mutation.
	for attempt := 0; attempt < 3; attempt++ {
		observed, err := readLatestTurn(client, result.ThreadID)
		if err != nil || observed == nil || !strings.EqualFold(observed.ID, result.TurnID) {
			return result
		}
		result.TurnStatus = observed.Status
		if observed.Status == "interrupted" {
			result.State, result.Reason = Observed, ""
			return result
		}
		if observed.Status != "inProgress" || attempt == 2 {
			return result
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result
		case <-timer.C:
		}
	}
	return result
}

func validTurnIdentifier(id string) bool {
	return uuidPattern.MatchString(id) && id != "00000000-0000-0000-0000-000000000000"
}

var errUnmaterializedTurnList = errors.New("native turn history is not materialized")

func isUnmaterializedTurnList(raw json.RawMessage, threadID string) bool {
	var reply struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	return validTurnIdentifier(threadID) && json.Unmarshal(raw, &reply) == nil && reply.Code == -32600 &&
		reply.Message == "thread "+threadID+" is not materialized yet; thread/turns/list is unavailable before first user message"
}

func readLatestTurn(client *rpcClient, threadID string) (*TurnState, error) {
	var reply struct {
		Data []struct {
			TurnState
			Items []json.RawMessage `json:"items"`
		} `json:"data"`
	}
	err := client.call("thread/turns/list", map[string]any{
		"threadId": threadID, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded",
	}, &reply)
	if err != nil {
		return nil, err
	}
	if reply.Data == nil || len(reply.Data) > 1 {
		return nil, errors.New("invalid bounded native turn read")
	}
	if len(reply.Data) == 0 {
		return nil, nil
	}
	turn := reply.Data[0]
	if !validTurnIdentifier(turn.ID) || len(turn.Items) != 0 {
		return nil, errors.New("invalid native turn metadata")
	}
	switch turn.Status {
	case "inProgress", "interrupted", "completed", "failed":
		return &turn.TurnState, nil
	default:
		return nil, errors.New("unknown native turn status")
	}
}
