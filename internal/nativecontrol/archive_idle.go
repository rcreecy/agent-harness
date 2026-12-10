package nativecontrol

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

// ArchiveUnusedWritableWorker archives one persistent writer that has never
// started a turn. The callback durably reserves the attempt and returns whether
// this invocation may issue the mutation. Replay can still verify the archive.
func ArchiveUnusedWritableWorker(ctx context.Context, socket, workspace, profile, threadID string,
	reserve func() (bool, error),
) (Inspection, error) {
	if err := validateWritablePaths(socket, workspace, profile); err != nil {
		return Inspection{}, err
	}
	if !validTurnIdentifier(threadID) || reserve == nil {
		return Inspection{}, errors.New("archive requires an exact native thread UUID and a reservation callback")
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
	return archiveUnusedWritableWorker(newSocketRPC(ctx, conn), filepath.Clean(workspace), filepath.Clean(profile), threadID, reserve)
}

func archiveUnusedWritableWorker(client *rpcClient, workspace, profile, threadID string, reserve func() (bool, error)) (Inspection, error) {
	home, err := client.initialize()
	if err != nil {
		return Inspection{State: Unknown, Reason: "initialization_unavailable"}, nil
	}
	if !cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile) {
		return Inspection{State: Mismatch, Reason: "workspace_write_profile_mismatch"}, nil
	}
	if reason := checkMXCWorkspace(client, workspace); reason != "" {
		return Inspection{State: Unknown, Reason: reason}, nil
	}
	archived, err := listedArchivedWorker(client, workspace, threadID)
	if err != nil {
		return Inspection{State: Unknown, Reason: "archived_worker_listing_unconfirmed"}, nil
	}
	if !archived {
		before := inspectThread(client, workspace, threadID)
		if before.State != Observed {
			return before, nil
		}
		if before.Thread.Ephemeral || (before.Thread.Status != "idle" && before.Thread.Status != "notLoaded") ||
			(before.Goal != nil && before.Goal.Status != "paused") {
			before.State, before.Reason = Mismatch, "archive_requires_idle_persistent_worker_with_paused_or_absent_goal"
			return before, nil
		}
		if checked := confirmNoTurns(client, before, threadID); checked.State != Observed {
			return checked, nil
		}
	}
	fresh, err := reserve()
	if err != nil {
		return Inspection{}, err
	}
	if !archived && !fresh {
		return Inspection{State: Unknown, Reason: "prior_archive_attempt_unconfirmed"}, nil
	}
	if !archived {
		var ack map[string]any
		if err := client.call("thread/archive", map[string]string{"threadId": threadID}, &ack); err != nil || len(ack) != 0 {
			return Inspection{State: Unknown, Reason: "archive_write_unconfirmed"}, nil
		}
	}
	after := inspectThreadMetadata(client, workspace, threadID)
	if after.State != Observed {
		return after, nil
	}
	archived, err = listedArchivedWorker(client, workspace, threadID)
	if err != nil || !archived || after.Thread.Ephemeral || after.Thread.Status != "notLoaded" {
		return Inspection{State: Unknown, Reason: "archive_readback_unconfirmed", Thread: after.Thread}, nil
	}
	return confirmNoTurns(client, after, threadID), nil
}

func confirmNoTurns(client *rpcClient, result Inspection, threadID string) Inspection {
	turn, err := readLatestTurn(client, threadID)
	if err != nil {
		result.State, result.Reason = Unknown, "latest_turn_unconfirmed"
	} else if turn != nil {
		result.State, result.Reason, result.Turn = Mismatch, "archive_requires_worker_without_turn_history", turn
	}
	return result
}

func listedArchivedWorker(client *rpcClient, workspace, threadID string) (bool, error) {
	var list struct {
		Data       []pausedThreadMetadata `json:"data"`
		NextCursor *string                `json:"nextCursor"`
	}
	const limit = 16
	if err := client.call("thread/list", map[string]any{"cwd": workspace, "archived": true, "limit": limit}, &list); err != nil ||
		list.Data == nil || len(list.Data) > limit {
		return false, errors.New("archived worker listing unavailable")
	}
	found := false
	for _, thread := range list.Data {
		if strings.EqualFold(thread.ID, threadID) {
			if found || !thread.matchesWorkspace(workspace) || thread.Ephemeral == nil || *thread.Ephemeral {
				return false, errors.New("invalid archived worker binding")
			}
			found = true
		}
	}
	if !found && list.NextCursor != nil {
		return false, errors.New("archived worker listing exceeded read budget")
	}
	return found, nil
}
