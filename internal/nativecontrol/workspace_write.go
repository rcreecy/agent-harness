package nativecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"agent-harness/internal/core"
)

type threadSandbox struct {
	Type                string   `json:"type"`
	NetworkAccess       *bool    `json:"networkAccess"`
	WritableRoots       []string `json:"writableRoots"`
	ExcludeTmpdirEnvVar bool     `json:"excludeTmpdirEnvVar"`
	ExcludeSlashTmp     bool     `json:"excludeSlashTmp"`
}

func (sandbox threadSandbox) matchesWorkspaceWrite(workspace string) bool {
	if sandbox.Type != "workspaceWrite" || sandbox.NetworkAccess == nil || *sandbox.NetworkAccess ||
		!sandbox.ExcludeTmpdirEnvVar || !sandbox.ExcludeSlashTmp || sandbox.WritableRoots == nil {
		return false
	}
	for _, root := range sandbox.WritableRoots {
		if !cleanLocalPath(root) || !sameLocalPath(filepath.Clean(root), workspace) {
			return false
		}
	}
	return true
}

func checkMXCWorkspace(client *rpcClient, workspace string) string {
	_, reason := inspectMXCWorkspace(client, workspace)
	return reason
}

// A ready backend does not distinguish MXC from legacy implementations.
// Decode only the backend and native runtime selectors.
func inspectMXCWorkspace(client *rpcClient, workspace string) (core.ProfileRuntime, string) {
	var selectors core.ProfileRuntime
	var config struct {
		Config struct {
			Model           string `json:"model"`
			Provider        string `json:"model_provider"`
			ReasoningEffort string `json:"model_reasoning_effort"`
			Windows         struct {
				Sandbox string `json:"sandbox"`
			} `json:"windows"`
		} `json:"config"`
	}
	if err := client.call("config/read", map[string]any{"cwd": workspace, "includeLayers": false}, &config); err != nil ||
		config.Config.Windows.Sandbox != "mxc" {
		return selectors, "workspace_write_mxc_unconfirmed"
	}
	var readiness struct {
		Status string `json:"status"`
	}
	if err := client.call("windowsSandbox/readiness", struct{}{}, &readiness); err != nil || readiness.Status != "ready" {
		return selectors, "workspace_write_sandbox_unconfirmed"
	}
	return core.ProfileRuntime{Provider: config.Config.Provider, Model: config.Config.Model, ReasoningEffort: config.Config.ReasoningEffort}, ""
}

func validateWritablePaths(socket, workspace, profile string) error {
	if !cleanLocalPath(socket) || !cleanLocalPath(workspace) || !directDirectory(workspace) ||
		!cleanLocalPath(profile) || !directDirectory(profile) {
		return errors.New("writable worker requires exact local workspace, control socket and profile paths")
	}
	within := func(root, path string) bool {
		relative, err := filepath.Rel(root, path)
		return err == nil && filepath.IsLocal(relative)
	}
	if within(workspace, profile) || within(profile, workspace) || within(workspace, socket) {
		return errors.New("writable workspace must be separate from the native profile and control socket")
	}
	return nil
}

// CheckWritableWorker reopens one idle persistent thread to confirm the
// effective sandbox before dispatch. It never starts a turn or responds to
// native approvals. Callers must serialize this with their own dispatch.
func CheckWritableWorker(ctx context.Context, socket, workspace, profile, threadID string) (Inspection, error) {
	return checkWritableWorkerAtSocket(ctx, socket, workspace, profile, threadID, false, false)
}

func CheckManagedWorkspaceWriter(ctx context.Context, socket, workspace, profile, threadID string) (Inspection, error) {
	return checkWritableWorkerAtSocket(ctx, socket, workspace, profile, threadID, true, false)
}

func CheckUnassignedManagedWorkspaceWriter(ctx context.Context, socket, workspace, profile, threadID string) (Inspection, error) {
	return checkWritableWorkerAtSocket(ctx, socket, workspace, profile, threadID, true, true)
}

func checkWritableWorkerAtSocket(ctx context.Context, socket, workspace, profile, threadID string, requireHandoffTools, requireUnused bool) (Inspection, error) {
	if err := validateWritablePaths(socket, workspace, profile); err != nil {
		return Inspection{}, err
	}
	if !validTurnIdentifier(threadID) {
		return Inspection{}, errors.New("writable worker check requires an exact native thread UUID")
	}
	if err := ValidateControlSocket(socket); err != nil {
		return Inspection{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		return Inspection{State: Unknown, Reason: "control_socket_upgrade_unavailable"}, nil
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	checked := checkWritableWorkerPolicy(client, filepath.Clean(workspace), filepath.Clean(profile), threadID, requireUnused)
	if requireHandoffTools && checked.State == Observed && !checkWorkspaceHandoffTools(client, threadID) {
		checked.State, checked.Reason = Mismatch, "workspace_worker_handoff_tools_unconfirmed"
	}
	return checked, nil
}

func checkWorkspaceHandoffTools(client *rpcClient, threadID string) bool {
	var inventory struct {
		Data []struct {
			Name               string
			Tools              map[string]json.RawMessage
			ServerCapabilities json.RawMessage
			ToolsError         *string
		}
		NextCursor *string
	}
	if err := client.call("mcpServerStatus/list", map[string]any{
		"threadId": threadID, "detail": "toolsAndAuthOnly", "limit": 10,
	}, &inventory); err != nil || inventory.NextCursor != nil {
		return false
	}
	found := false
	for _, server := range inventory.Data {
		if server.Name == "codex_apps" && len(server.Tools) == 0 {
			continue
		}
		if found || server.Name != "agent_harness" || server.ToolsError != nil ||
			len(server.ServerCapabilities) == 0 || string(server.ServerCapabilities) == "null" || len(server.Tools) != 2 ||
			len(server.Tools["task_delivery_status"]) == 0 || len(server.Tools["task_complete_native_handoff"]) == 0 {
			return false
		}
		found = true
	}
	return found
}

func checkWritableWorker(client *rpcClient, workspace, profile, threadID string) Inspection {
	return checkWritableWorkerPolicy(client, workspace, profile, threadID, false)
}

func checkWritableWorkerPolicy(client *rpcClient, workspace, profile, threadID string, requireUnused bool) Inspection {
	home, err := client.initializeWithExperimental(requireUnused)
	if err != nil {
		return Inspection{State: Unknown, Reason: "initialization_unavailable"}
	}
	if !cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile) {
		return Inspection{State: Mismatch, Reason: "workspace_write_profile_mismatch"}
	}
	if reason := checkMXCWorkspace(client, workspace); reason != "" {
		return Inspection{State: Unknown, Reason: reason}
	}
	before := inspectThread(client, workspace, threadID)
	if before.State != Observed {
		return before
	}
	if before.Thread.Ephemeral || (before.Thread.Status != "idle" && before.Thread.Status != "notLoaded") ||
		before.Goal == nil || before.Goal.Status != "paused" {
		before.State, before.Reason = Mismatch, "workspace_write_worker_not_idle_with_paused_goal"
		return before
	}
	turn, err := readLatestTurn(client, threadID)
	if err != nil {
		return Inspection{State: Unknown, Reason: "latest_turn_unconfirmed"}
	}
	if turn != nil && turn.Status == "inProgress" {
		return Inspection{State: Mismatch, Reason: "workspace_write_worker_active_turn"}
	}
	if requireUnused {
		if reason := unusedWriterActivity(client, before, turn, threadID); reason != "" {
			return Inspection{State: Unknown, Reason: reason}
		}
	}
	var resumed struct {
		CWD               string               `json:"cwd"`
		ApprovalPolicy    string               `json:"approvalPolicy"`
		ApprovalsReviewer string               `json:"approvalsReviewer"`
		Sandbox           threadSandbox        `json:"sandbox"`
		Thread            pausedThreadMetadata `json:"thread"`
	}
	if err := client.call("thread/resume", map[string]any{"threadId": threadID, "excludeTurns": true}, &resumed); err != nil {
		return Inspection{State: Unknown, Reason: "workspace_write_resume_unconfirmed"}
	}
	if !strings.EqualFold(resumed.Thread.ID, threadID) || !resumed.Thread.matchesWorkspace(workspace) || !cleanLocalPath(resumed.CWD) ||
		!sameLocalPath(filepath.Clean(resumed.CWD), workspace) || !resumed.Thread.isIdlePersistentThread() ||
		resumed.ApprovalPolicy != "on-request" || resumed.ApprovalsReviewer != "user" || !resumed.Sandbox.matchesWorkspaceWrite(workspace) {
		return Inspection{State: Mismatch, Reason: "workspace_write_resume_policy_mismatch"}
	}
	after := inspectThread(client, workspace, threadID)
	if after.State == Observed && (after.Thread.Ephemeral || after.Thread.Status != "idle" || after.Goal == nil || after.Goal.Status != "paused") {
		after.State, after.Reason = Mismatch, "workspace_write_worker_changed_during_resume"
	}
	if after.State == Observed {
		latest, err := readLatestTurn(client, threadID)
		if err != nil {
			after.State, after.Reason = Unknown, "latest_turn_unconfirmed"
		} else if (turn == nil) != (latest == nil) || (turn != nil && *turn != *latest) {
			after.State, after.Reason = Mismatch, "workspace_write_worker_changed_during_resume"
		} else {
			after.Turn = latest
			if requireUnused {
				if reason := unusedWriterActivity(client, after, latest, threadID); reason != "" {
					return Inspection{State: Unknown, Reason: reason}
				}
			}
		}
	}
	return after
}

func unusedWriterActivity(client *rpcClient, observed Inspection, turn *TurnState, threadID string) string {
	if turn != nil || observed.Thread == nil || len(observed.Thread.ActiveFlags) != 0 {
		return "workspace_writer_has_turn_or_pending_activity"
	}
	return outstandingArchiveActivity(client, threadID)
}
