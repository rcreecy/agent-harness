package nativecontrol

import (
	"context"
	"encoding/json"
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
	if reserve == nil {
		return Inspection{}, errors.New("archive requires a reservation callback")
	}
	return archiveWritableWorkerAtSocket(ctx, socket, workspace, profile, threadID, func(bool) (bool, error) { return reserve() }, false)
}

// ArchiveCompletedManagedWriter archives the exact quiescent writer. The
// caller must independently validate assignment and delivery before reserving.
func ArchiveCompletedManagedWriter(ctx context.Context, socket, workspace, profile, threadID string,
	reserve func(alreadyArchived bool) (bool, error),
) (Inspection, error) {
	return archiveWritableWorkerAtSocket(ctx, socket, workspace, profile, threadID, reserve, true)
}

func archiveWritableWorkerAtSocket(ctx context.Context, socket, workspace, profile, threadID string,
	reserve func(bool) (bool, error), completed bool,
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
	return archiveWritableWorker(newSocketRPC(ctx, conn), filepath.Clean(workspace), filepath.Clean(profile), threadID, reserve, completed)
}

func archiveUnusedWritableWorker(client *rpcClient, workspace, profile, threadID string, reserve func() (bool, error)) (Inspection, error) {
	return archiveWritableWorker(client, workspace, profile, threadID, func(bool) (bool, error) { return reserve() }, false)
}

func archiveWritableWorker(client *rpcClient, workspace, profile, threadID string, reserve func(bool) (bool, error), completed bool) (Inspection, error) {
	home, err := client.initializeWithExperimental(completed)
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
		if checked := confirmArchiveTurnHistory(client, before, threadID, completed); checked.State != Observed {
			return checked, nil
		}
	}
	if completed && !archived {
		if reason := outstandingArchiveActivity(client, threadID); reason != "" {
			return Inspection{State: Unknown, Reason: reason}, nil
		}
		for _, key := range []string{"ancestorThreadId", "attachedToThreadId"} {
			var related struct {
				Data       []json.RawMessage
				NextCursor *string
			}
			if err := client.call("thread/list", map[string]any{key: threadID, "archived": false, "limit": 1}, &related); err != nil || related.Data == nil {
				return Inspection{State: Unknown, Reason: "native_archive_related_threads_unconfirmed"}, nil
			}
			if len(related.Data) != 0 || related.NextCursor != nil {
				return Inspection{State: Mismatch, Reason: "native_archive_related_threads_outstanding"}, nil
			}
		}
	}
	fresh, err := reserve(archived)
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
	return confirmArchiveTurnHistory(client, after, threadID, completed), nil
}

func confirmArchiveTurnHistory(client *rpcClient, result Inspection, threadID string, completed bool) Inspection {
	turn, err := readLatestTurn(client, threadID)
	if err != nil {
		result.State, result.Reason = Unknown, "latest_turn_unconfirmed"
	} else if !completed && turn != nil {
		result.State, result.Reason, result.Turn = Mismatch, "archive_requires_worker_without_turn_history", turn
	} else if completed && (turn == nil || turn.Status == "inProgress") {
		result.State, result.Reason, result.Turn = Mismatch, "archive_requires_worker_with_terminal_turn", turn
	} else if completed {
		result.Turn = turn
	}
	return result
}

func outstandingArchiveActivity(client *rpcClient, threadID string) string {
	for _, method := range []string{"thread/queue/list", "thread/backgroundTerminals/list"} {
		var list struct {
			Data       []json.RawMessage
			NextCursor *string
		}
		if err := client.call(method, map[string]any{"threadId": threadID, "limit": 1}, &list); err != nil || list.Data == nil || len(list.Data) > 1 {
			return "native_archive_activity_unconfirmed"
		}
		if len(list.Data) != 0 || list.NextCursor != nil {
			return "native_archive_outstanding_activity"
		}
	}
	return ""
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
