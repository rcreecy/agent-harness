package nativecontrol

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// ProvisionSnapshotReviewer pins the isolated MXC profile while requesting a
// read-only thread. A mismatch before thread/start has no native effect.
func ProvisionSnapshotReviewer(ctx context.Context, socket, workspace, profile string, recordIdentity func(string) error) (ProvisionResult, error) {
	if recordIdentity == nil {
		return ProvisionResult{}, errors.New("snapshot reviewer requires a durable native identity checkpoint")
	}
	if err := validateWritablePaths(socket, workspace, profile); err != nil {
		return ProvisionResult{}, err
	}
	if err := ValidateControlSocket(socket); err != nil {
		return ProvisionResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		return ProvisionResult{State: Unknown, Reason: "control_socket_upgrade_unavailable"}, nil
	}
	defer conn.CloseNow()
	return provisionPausedThreadWithPolicy(ctx, newSocketRPC(ctx, conn), workspace, profile, false, recordIdentity), nil
}

// CheckSnapshotReviewer confirms that resuming the exact snapshot session
// preserves its read-only policy, user approvals and bounded handoff catalog.
// The caller must validate the snapshot and fence competing dispatch.
func CheckSnapshotReviewer(ctx context.Context, socket, workspace, profile, threadID string) (Inspection, error) {
	if err := validateWritablePaths(socket, workspace, profile); err != nil {
		return Inspection{}, errors.New("snapshot reviewer requires a separate direct workspace, control socket and profile")
	}
	if !validTurnIdentifier(threadID) {
		return Inspection{}, errors.New("snapshot reviewer requires an exact native thread UUID")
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
	return checkSnapshotReviewer(newSocketRPC(ctx, conn), workspace, profile, threadID), nil
}

func checkSnapshotReviewer(client *rpcClient, workspace, profile, threadID string) Inspection {
	home, err := client.initializeWithExperimental(true)
	if err != nil || !cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile) {
		return Inspection{State: Mismatch, Reason: "snapshot_reviewer_profile_unconfirmed"}
	}
	if reason := checkMXCWorkspace(client, workspace); reason != "" {
		return Inspection{State: Unknown, Reason: reason}
	}
	before := inspectThread(client, workspace, threadID)
	if before.State != Observed {
		return before
	}
	if before.Thread.Ephemeral || (before.Thread.Status != "idle" && before.Thread.Status != "notLoaded") ||
		len(before.Thread.ActiveFlags) != 0 || before.Goal == nil || before.Goal.Status != "paused" {
		return Inspection{State: Mismatch, Reason: "snapshot_reviewer_not_idle_with_paused_goal"}
	}
	turn, err := readLatestTurn(client, threadID)
	if err != nil {
		return Inspection{State: Unknown, Reason: "latest_turn_unconfirmed"}
	}
	if reason := unusedWriterActivity(client, before, turn, threadID); reason != "" {
		return Inspection{State: Mismatch, Reason: reason}
	}
	var resumed struct {
		CWD               string               `json:"cwd"`
		ApprovalPolicy    string               `json:"approvalPolicy"`
		ApprovalsReviewer string               `json:"approvalsReviewer"`
		Sandbox           threadSandbox        `json:"sandbox"`
		Thread            pausedThreadMetadata `json:"thread"`
	}
	if err := client.call("thread/resume", map[string]any{"threadId": threadID, "excludeTurns": true}, &resumed); err != nil {
		return Inspection{State: Unknown, Reason: "snapshot_reviewer_resume_unconfirmed"}
	}
	if !strings.EqualFold(resumed.Thread.ID, threadID) || !resumed.Thread.matchesWorkspace(workspace) ||
		!cleanLocalPath(resumed.CWD) || !sameLocalPath(filepath.Clean(resumed.CWD), workspace) ||
		!resumed.Thread.isIdlePersistentThread() || resumed.ApprovalPolicy != "on-request" || resumed.ApprovalsReviewer != "user" ||
		resumed.Sandbox.Type != "readOnly" || (resumed.Sandbox.NetworkAccess != nil && *resumed.Sandbox.NetworkAccess) ||
		len(resumed.Sandbox.WritableRoots) != 0 {
		return Inspection{State: Mismatch, Reason: "snapshot_reviewer_resume_policy_mismatch"}
	}
	if !checkWorkspaceHandoffTools(client, threadID) {
		return Inspection{State: Mismatch, Reason: "workspace_worker_handoff_tools_unconfirmed"}
	}
	after := inspectThread(client, workspace, threadID)
	if after.State != Observed {
		return after
	}
	if after.Thread.Ephemeral || after.Thread.Status != "idle" || after.Goal == nil || after.Goal.Status != "paused" {
		return Inspection{State: Mismatch, Reason: "snapshot_reviewer_changed_during_resume"}
	}
	latest, err := readLatestTurn(client, threadID)
	if err != nil {
		return Inspection{State: Unknown, Reason: "latest_turn_unconfirmed"}
	}
	if reason := unusedWriterActivity(client, after, latest, threadID); reason != "" {
		return Inspection{State: Mismatch, Reason: reason}
	}
	return after
}
