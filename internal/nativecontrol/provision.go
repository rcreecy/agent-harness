package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"agent-harness/internal/core"
)

const provisionGoalObjective = "Agent Harness intake hold. Keep this Goal paused pending an authorized assignment."
const provisionGoalBudget = 100

// ProvisionResult separates an observed paused allocation from an uncertain
// effect. Attempted means the thread/start request could have been submitted.
// ThreadID is present only after the runtime confirms the workspace binding.
type ProvisionResult struct {
	State     State                `json:"state"`
	Reason    string               `json:"reason,omitempty"`
	Attempted bool                 `json:"attempted"`
	ThreadID  string               `json:"thread_id,omitempty"`
	Thread    *ThreadState         `json:"thread,omitempty"`
	Goal      *GoalState           `json:"goal,omitempty"`
	Runtime   *core.ProfileRuntime `json:"observed_runtime,omitempty"`
}

// ProvisionPaused establishes an inert native thread through an explicitly
// supplied local Codex socket. The caller must authorize and persist the intent
// before calling. Uncertain results require reconciliation rather than a retry.
func ProvisionPaused(ctx context.Context, socketPath, workspace string) (ProvisionResult, error) {
	return provisionThread(ctx, socketPath, workspace, "", false, false, core.ProfileRuntime{})
}

// ProvisionPausedWritable checks the operator-bound private profile and MXC
// configuration before requesting a workspace-write thread. Its caller owns
// workspace isolation and must persist a reservation before the request.
func ProvisionPausedWritable(ctx context.Context, socketPath, workspace, profile string) (ProvisionResult, error) {
	if err := validateWritablePaths(socketPath, workspace, profile); err != nil {
		return ProvisionResult{}, err
	}
	return provisionThread(ctx, socketPath, workspace, profile, true, false, core.ProfileRuntime{})
}

// PrepareFreshWriter creates a task-specific thread using the managed writer
// policy. The caller must own the launch reservation and submit the first turn.
func PrepareFreshWriter(ctx context.Context, socketPath, workspace, profile string, required core.ProfileRuntime) (ProvisionResult, error) {
	if err := validateWritablePaths(socketPath, workspace, profile); err != nil {
		return ProvisionResult{}, err
	}
	return provisionThread(ctx, socketPath, workspace, profile, true, true, required)
}

// PrepareFreshSnapshotReviewer observes a goal-free read-only thread on the
// delegated MXC runtime before any review directive can be submitted.
func PrepareFreshSnapshotReviewer(ctx context.Context, socketPath, workspace, profile string, required core.ProfileRuntime) (ProvisionResult, error) {
	if err := validateWritablePaths(socketPath, workspace, profile); err != nil {
		return ProvisionResult{}, err
	}
	return provisionThread(ctx, socketPath, workspace, profile, false, true, required)
}

func provisionThread(ctx context.Context, socketPath, workspace, profile string, writable, fresh bool, required core.ProfileRuntime) (ProvisionResult, error) {
	if !cleanLocalPath(socketPath) || !cleanLocalPath(workspace) {
		return ProvisionResult{}, errors.New("paused provisioning requires clean absolute local paths")
	}
	socketPath, workspace = filepath.Clean(socketPath), filepath.Clean(workspace)
	if !directDirectory(workspace) {
		return ProvisionResult{}, errors.New("provisioning workspace must be a direct local directory")
	}
	if !directDirectory(filepath.Dir(socketPath)) {
		return ProvisionResult{State: Unknown, Reason: "control_socket_directory_unavailable"}, nil
	}
	socketInfo, err := os.Lstat(socketPath)
	if err != nil {
		return ProvisionResult{State: Unknown, Reason: "control_socket_unavailable"}, nil
	}
	if socketInfo.Mode()&os.ModeSocket == 0 || socketInfo.Mode()&os.ModeSymlink != 0 {
		return ProvisionResult{}, errors.New("control endpoint must be a direct local socket")
	}

	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socketPath)
	if err != nil {
		return ProvisionResult{State: Unknown, Reason: "control_socket_upgrade_unavailable"}, nil
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	if fresh {
		return startThreadWithPolicy(ctx, client, workspace, profile, writable, true, required, nil, nil), nil
	}
	return provisionPausedThread(ctx, client, workspace, profile), nil
}

type pausedThreadMetadata struct {
	ID        string          `json:"id"`
	CWD       string          `json:"cwd"`
	Ephemeral *bool           `json:"ephemeral"`
	Turns     json.RawMessage `json:"turns"`
	Status    struct {
		Type        string   `json:"type"`
		ActiveFlags []string `json:"activeFlags"`
	} `json:"status"`
}

func (t pausedThreadMetadata) matchesWorkspace(workspace string) bool {
	return cleanLocalPath(t.CWD) && sameLocalPath(filepath.Clean(t.CWD), workspace)
}

func (t pausedThreadMetadata) isIdlePersistentThread() bool {
	return t.Ephemeral != nil && !*t.Ephemeral && t.Status.Type == "idle" &&
		len(t.Status.ActiveFlags) == 0 && (t.Turns == nil || bytes.Equal(bytes.TrimSpace(t.Turns), []byte("[]")))
}

func provisionPausedThread(ctx context.Context, client *rpcClient, workspace, profile string) ProvisionResult {
	return provisionPausedThreadWithPolicy(ctx, client, workspace, profile, profile != "", nil, nil)
}

func provisionPausedThreadWithPolicy(ctx context.Context, client *rpcClient, workspace, profile string, writable bool,
	recordIdentity, reserveGoal func(string) error,
) ProvisionResult {
	return startThreadWithPolicy(ctx, client, workspace, profile, writable, false, core.ProfileRuntime{}, recordIdentity, reserveGoal)
}

func startThreadWithPolicy(ctx context.Context, client *rpcClient, workspace, profile string, writable, fresh bool,
	required core.ProfileRuntime, recordIdentity, reserveGoal func(string) error,
) ProvisionResult {
	home, err := client.initialize()
	if err != nil {
		return ProvisionResult{State: Unknown, Reason: "initialization_unavailable"}
	}
	if profile != "" {
		if !cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile) {
			return ProvisionResult{State: Mismatch, Reason: "workspace_write_profile_mismatch"}
		}
		settings, reason := inspectMXCWorkspace(client, workspace)
		if reason != "" {
			return ProvisionResult{State: Unknown, Reason: reason}
		}
		if fresh && !required.Matches(settings) {
			return ProvisionResult{State: Mismatch, Reason: "delegated_runtime_does_not_match_profile_requirements"}
		}
	}
	if ctx.Err() != nil {
		return ProvisionResult{State: Unknown, Reason: "provisioning_cancelled_before_thread_start"}
	}
	var started struct {
		CWD               string               `json:"cwd"`
		Model             string               `json:"model"`
		ModelProvider     string               `json:"modelProvider"`
		ReasoningEffort   string               `json:"reasoningEffort"`
		ApprovalPolicy    string               `json:"approvalPolicy"`
		ApprovalsReviewer string               `json:"approvalsReviewer"`
		Sandbox           threadSandbox        `json:"sandbox"`
		Thread            pausedThreadMetadata `json:"thread"`
	}
	result := ProvisionResult{State: Unknown, Attempted: true}
	params := map[string]any{
		"cwd": workspace, "sandbox": "read-only", "approvalPolicy": "on-request",
		"approvalsReviewer": "user", "ephemeral": false,
	}
	expectedSandbox := "readOnly"
	if writable {
		expectedSandbox = "workspaceWrite"
		params["sandbox"] = "workspace-write"
	}
	if err := client.call("thread/start", params, &started); err != nil {
		result.Reason = "thread_start_unconfirmed"
		return result
	}
	if !uuidPattern.MatchString(started.Thread.ID) {
		result.Reason = "invalid_thread_start_binding"
		return result
	}
	if !started.Thread.matchesWorkspace(workspace) || !cleanLocalPath(started.CWD) ||
		!sameLocalPath(filepath.Clean(started.CWD), workspace) {
		result.State, result.Reason = Mismatch, "thread_start_workspace_mismatch"
		return result
	}
	result.ThreadID = started.Thread.ID
	if !started.Thread.isIdlePersistentThread() || started.ApprovalPolicy != "on-request" ||
		started.ApprovalsReviewer != "user" || started.Sandbox.Type != expectedSandbox ||
		(started.Sandbox.NetworkAccess != nil && *started.Sandbox.NetworkAccess) {
		result.State, result.Reason = Mismatch, "thread_start_policy_or_state_mismatch"
		return result
	}
	if writable && !started.Sandbox.matchesWorkspaceWrite(workspace) {
		result.State, result.Reason = Mismatch, "workspace_write_policy_mismatch"
		return result
	}
	if fresh && !writable && len(started.Sandbox.WritableRoots) != 0 {
		result.State, result.Reason = Mismatch, "snapshot_reviewer_writable_roots_present"
		return result
	}
	if recordIdentity != nil && recordIdentity(result.ThreadID) != nil {
		result.Reason = "native_thread_identity_checkpoint_unconfirmed"
		return result
	}

	var goalReply struct {
		Goal json.RawMessage `json:"goal"`
	}
	getGoal := map[string]string{"threadId": result.ThreadID}
	if err := client.call("thread/goal/get", getGoal, &goalReply); err != nil || goalReply.Goal == nil {
		result.Reason = "initial_goal_state_unconfirmed"
		return result
	}
	if !isNull(goalReply.Goal) {
		result.State, result.Reason = Mismatch, "new_thread_already_has_goal"
		return result
	}
	if fresh {
		effective := core.ProfileRuntime{Provider: started.ModelProvider, Model: started.Model, ReasoningEffort: started.ReasoningEffort}
		if effective.Valid() && effective != (core.ProfileRuntime{}) {
			result.Runtime = &effective
		}
		if required != (core.ProfileRuntime{}) && (result.Runtime == nil || !required.Matches(effective)) {
			result.State, result.Reason = Mismatch, "observed_runtime_does_not_match_profile_requirements"
			return result
		}
		if !checkWorkspaceHandoffTools(client, result.ThreadID) {
			result.State, result.Reason = Mismatch, "workspace_worker_handoff_tools_unconfirmed"
			return result
		}
		result.State, result.Thread = Observed, &ThreadState{Status: started.Thread.Status.Type}
		return result
	}
	if reserveGoal != nil && reserveGoal(result.ThreadID) != nil {
		result.Reason = "paused_goal_reservation_unconfirmed"
		return result
	}
	goalReply.Goal = nil
	if goalReply.Goal, err = setProvisionGoal(client, result.ThreadID); err != nil {
		result.Reason = "paused_goal_write_unconfirmed"
		return result
	}
	if _, err := confirmedProvisionGoal(goalReply.Goal, result.ThreadID); err != nil {
		result.State, result.Reason = Mismatch, "paused_goal_write_readback_mismatch"
		return result
	}

	var current struct {
		Thread pausedThreadMetadata `json:"thread"`
	}
	if err := client.call("thread/read", map[string]any{"threadId": result.ThreadID, "includeTurns": false}, &current); err != nil {
		result.Reason = "provisioned_thread_readback_unavailable"
		return result
	}
	if !strings.EqualFold(current.Thread.ID, result.ThreadID) || !current.Thread.matchesWorkspace(workspace) ||
		!current.Thread.isIdlePersistentThread() {
		result.State, result.Reason = Mismatch, "provisioned_thread_readback_mismatch"
		return result
	}
	result.Thread = &ThreadState{Status: current.Thread.Status.Type}

	goalReply.Goal = nil
	if err := client.call("thread/goal/get", getGoal, &goalReply); err != nil || goalReply.Goal == nil {
		result.Reason = "paused_goal_readback_unavailable"
		return result
	}
	goal, err := confirmedProvisionGoal(goalReply.Goal, result.ThreadID)
	if err != nil {
		result.State, result.Reason = Mismatch, "paused_goal_readback_mismatch"
		return result
	}
	result.State, result.Goal = Observed, goal
	return result
}

func setProvisionGoal(client *rpcClient, threadID string) (json.RawMessage, error) {
	var reply struct {
		Goal json.RawMessage `json:"goal"`
	}
	err := client.call("thread/goal/set", map[string]any{
		"threadId": threadID, "objective": provisionGoalObjective, "status": "paused", "tokenBudget": provisionGoalBudget,
	}, &reply)
	return reply.Goal, err
}

func confirmedProvisionGoal(raw json.RawMessage, threadID string) (*GoalState, error) {
	goal, err := decodeGoal(raw, threadID)
	if err != nil {
		return nil, err
	}
	var body struct {
		Objective string `json:"objective"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Objective != provisionGoalObjective ||
		goal.Status != "paused" || goal.TokenBudget == nil || *goal.TokenBudget != provisionGoalBudget ||
		goal.TokensUsed != 0 || goal.TimeUsedSeconds != 0 {
		return nil, errors.New("unexpected paused Goal")
	}
	return goal, nil
}
