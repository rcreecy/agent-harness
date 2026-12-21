package nativecontrol

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"time"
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
	return archiveWorkerAtSocket(ctx, socket, workspace, profile, threadID, func(bool) (bool, error) { return reserve() }, false, archiveTurnConstraint{}, nil)
}

// ArchiveCompletedManagedWriter archives the exact quiescent writer. The
// caller must independently validate assignment and delivery before reserving.
func ArchiveCompletedManagedWriter(ctx context.Context, socket, workspace, profile, threadID, settledTurn string, authorizeReload func() error,
	reserve func(alreadyArchived bool) (bool, error),
) (Inspection, error) {
	return archiveWorkerAtSocket(ctx, socket, workspace, profile, threadID, reserve, true, archiveTurnConstraint{id: settledTurn, authorizeReload: authorizeReload}, nil)
}

// ArchiveInterruptedManagedWriter requires the same interrupted turn before
// archive submission and during archive readback.
func ArchiveInterruptedManagedWriter(ctx context.Context, socket, workspace, profile, threadID, turnID string, authorizeReload func() error,
	reserve func(alreadyArchived bool) (bool, error),
) (Inspection, error) {
	if !validTurnIdentifier(turnID) {
		return Inspection{}, errors.New("archive requires the exact interrupted turn UUID")
	}
	return archiveWorkerAtSocket(ctx, socket, workspace, profile, threadID, reserve, true, archiveTurnConstraint{id: turnID, interrupted: true, authorizeReload: authorizeReload}, nil)
}

// ArchiveUnhandedArtifactWriter requires the exact completed turn before archive and at readback.
func ArchiveUnhandedArtifactWriter(ctx context.Context, socket, workspace, profile, threadID, turnID string, authorizeReload func() error,
	reserve func(alreadyArchived bool) (bool, error),
) (Inspection, error) {
	if !validTurnIdentifier(turnID) {
		return Inspection{}, errors.New("archive requires the exact completed turn UUID")
	}
	return archiveWorkerAtSocket(ctx, socket, workspace, profile, threadID, reserve, true, archiveTurnConstraint{id: turnID, completedOnly: true, authorizeReload: authorizeReload}, nil)
}

// ArchiveSnapshotReviewer retires a quiescent snapshot reviewer. Empty and
// terminal turn histories are supported. The durable callback fences resend.
func ArchiveSnapshotReviewer(ctx context.Context, socket, workspace, profile, threadID, settledTurn string, authorizeReload func() error,
	reserve func(alreadyArchived bool) (bool, error), beforeHistory func() (bool, error), goalAttempted bool,
) (Inspection, error) {
	return archiveWorkerAtSocket(ctx, socket, workspace, profile, threadID, reserve, false,
		archiveTurnConstraint{id: settledTurn, authorizeReload: authorizeReload}, &snapshotArchiveGoal{beforeHistory, goalAttempted})
}

type snapshotArchiveGoal struct {
	reserve   func() (bool, error)
	attempted bool
}

// InspectQuiescentManagedWorker observes native worker custody without loading
// or changing the thread. The caller must separately fence new work.
func InspectQuiescentManagedWorker(ctx context.Context, socket, workspace, profile, threadID string) (Inspection, error) {
	return inspectQuiescentManagedWorkerAtSocket(ctx, socket, workspace, profile, threadID, "", nil)
}

// RecheckTerminalManagedWorker may load one exact Goal-free terminal worker
// to restore its native activity view. Call only during confirmed settlement or closeout
// with the original runtime, workspace and turn bound and dispatch fenced.
func RecheckTerminalManagedWorker(ctx context.Context, socket, workspace, profile, threadID, turnID string, authorizeReload func() error) (Inspection, error) {
	if !validTurnIdentifier(turnID) {
		return Inspection{}, errors.New("terminal worker recheck requires an exact native turn UUID")
	}
	return inspectQuiescentManagedWorkerAtSocket(ctx, socket, workspace, profile, threadID, turnID, authorizeReload)
}

func inspectQuiescentManagedWorkerAtSocket(ctx context.Context, socket, workspace, profile, threadID, reloadTurn string, authorizeReload func() error) (Inspection, error) {
	if err := validateWritablePaths(socket, workspace, profile); err != nil {
		return Inspection{}, err
	}
	if !validTurnIdentifier(threadID) {
		return Inspection{}, errors.New("managed worker inspection requires an exact native thread UUID")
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
	home, err := client.initializeWithExperimental(true)
	if err != nil || !cleanLocalPath(home) || !sameLocalPath(filepath.Clean(home), profile) {
		return Inspection{State: Unknown, Reason: "workspace_write_profile_unconfirmed"}, nil
	}
	if reason := checkMXCWorkspace(client, workspace); reason != "" {
		return Inspection{State: Unknown, Reason: reason}, nil
	}
	return inspectManagedWorkerWithTerminalReload(client, workspace, threadID, reloadTurn, authorizeReload)
}

func inspectManagedWorkerWithTerminalReload(client *rpcClient, workspace, threadID, reloadTurn string, authorizeReload func() error) (Inspection, error) {
	before := inspectQuiescentWorker(client, workspace, threadID)
	if reloadTurn == "" || authorizeReload == nil || !before.canReloadTerminalWorker(archiveTurnConstraint{id: reloadTurn}) {
		return before, nil
	}
	archived, err := listedArchivedWorker(client, workspace, threadID)
	if err != nil {
		return Inspection{State: Unknown, Reason: "archived_worker_listing_unconfirmed"}, nil
	}
	if archived {
		return Inspection{State: Mismatch, Reason: "repair_closeout_requires_reconciling_observed_archive"}, nil
	}
	if err := authorizeReload(); err != nil {
		return Inspection{}, err
	}
	return reloadTerminalWorker(client, workspace, threadID, *before.Turn, false), nil
}

type archiveTurnConstraint struct {
	id              string
	interrupted     bool
	completedOnly   bool
	authorizeReload func() error
}

func archiveWorkerAtSocket(ctx context.Context, socket, workspace, profile, threadID string,
	reserve func(bool) (bool, error), completed bool, turn archiveTurnConstraint, snapshot *snapshotArchiveGoal,
) (Inspection, error) {
	if err := validateWritablePaths(socket, workspace, profile); err != nil {
		return Inspection{}, err
	}
	if !validTurnIdentifier(threadID) || reserve == nil {
		return Inspection{}, errors.New("archive requires an exact native thread UUID and a reservation callback")
	}
	if turn.id != "" && !validTurnIdentifier(turn.id) {
		return Inspection{}, errors.New("archive requires an exact native turn UUID")
	}
	if err := ValidateControlSocket(socket); err != nil {
		return Inspection{}, err
	}
	limit := inspectLimit
	if turn.authorizeReload != nil {
		// Loading a cold terminal thread and rechecking quiescence can exceed a metadata read deadline.
		limit = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		return Inspection{State: Unknown, Reason: "control_socket_upgrade_unavailable"}, nil
	}
	defer conn.CloseNow()
	return archiveWorker(newSocketRPC(ctx, conn), filepath.Clean(workspace), filepath.Clean(profile), threadID, reserve, completed, turn, snapshot)
}

func archiveUnusedWritableWorker(client *rpcClient, workspace, profile, threadID string, reserve func() (bool, error)) (Inspection, error) {
	return archiveWorker(client, workspace, profile, threadID, func(bool) (bool, error) { return reserve() }, false, archiveTurnConstraint{}, nil)
}

func archiveWorker(client *rpcClient, workspace, profile, threadID string, reserve func(bool) (bool, error), completed bool, turn archiveTurnConstraint, snapshot *snapshotArchiveGoal) (Inspection, error) {
	if snapshot != nil && snapshot.reserve != nil {
		// Recovery can perform two bounded quiescence reads, a Goal write
		// and archive on one connection within the original time limit.
		client.frameLimit = 2 * maxFrames
	}
	home, err := client.initializeWithExperimental(completed || snapshot != nil)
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
	verifyRecoveryGoal := snapshot != nil && snapshot.attempted
	var reloadedTurn *TurnState
	if !archived {
		var before Inspection
		if snapshot != nil {
			before = inspectQuiescentWorkerAllowEmpty(client, workspace, threadID)
			if before.Reason == "snapshot_reviewer_history_not_materialized" && snapshot.reserve != nil {
				materialized, err := materializeSnapshotArchiveGoal(client, workspace, threadID, snapshot.reserve)
				if err != nil || materialized.State != Observed {
					return materialized, err
				}
				verifyRecoveryGoal = true
				before = inspectQuiescentWorkerAllowEmpty(client, workspace, threadID)
			}
			if before.State == Observed && verifyRecoveryGoal && (before.Turn != nil || !exactProvisionGoalObserved(client, threadID)) {
				return Inspection{State: Unknown, Reason: "snapshot_archive_goal_readback_unconfirmed"}, nil
			}
		} else if completed {
			before = inspectQuiescentWorker(client, workspace, threadID)
		} else {
			before = inspectIdleWriterWithHistory(client, workspace, threadID, false)
		}
		if turn.authorizeReload != nil && !verifyRecoveryGoal && (snapshot != nil || (completed && turn.id != "")) && before.canReloadTerminalWorker(turn) {
			if err := turn.authorizeReload(); err != nil {
				return Inspection{}, err
			}
			reloadedTurn = before.Turn
			before = reloadTerminalWorker(client, workspace, threadID, *reloadedTurn, snapshot != nil)
		}
		if before.State != Observed {
			return before, nil
		}
		if turn.interrupted && (before.Turn == nil || *before.Turn != (TurnState{ID: turn.id, Status: "interrupted"})) {
			return Inspection{State: Mismatch, Reason: "archive_requires_exact_interrupted_turn", Turn: before.Turn}, nil
		}
		if turn.completedOnly && (before.Turn == nil || *before.Turn != (TurnState{ID: turn.id, Status: "completed"})) {
			return Inspection{State: Mismatch, Reason: "archive_requires_exact_completed_turn", Turn: before.Turn}, nil
		}
		if turn.id != "" && !turn.interrupted && (before.Goal != nil || before.Turn == nil || before.Turn.ID != turn.id) {
			return Inspection{State: Mismatch, Reason: "archive_requires_exact_goal_free_settled_turn", Turn: before.Turn}, nil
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
	if snapshot == nil {
		after = confirmArchiveTurnHistory(client, after, threadID, completed)
	} else {
		// The App Server stops exposing the full live Goal/activity view
		// after archive. A readback must follow a recorded Harness attempt,
		// created only after the live quiescence checks above.
		var turnErr error
		after.Turn, turnErr = readLatestTurn(client, threadID)
		if turnErr != nil || len(after.Thread.ActiveFlags) != 0 || (after.Turn != nil && (verifyRecoveryGoal || after.Turn.Status == "inProgress")) {
			return Inspection{State: Unknown, Reason: "archived_snapshot_reviewer_turn_unconfirmed"}, nil
		}
	}
	if after.State == Observed && turn.interrupted && (after.Turn == nil || *after.Turn != (TurnState{ID: turn.id, Status: "interrupted"})) {
		after.State, after.Reason = Mismatch, "archived_interrupted_turn_mismatch"
	}
	if after.State == Observed && turn.completedOnly && (after.Turn == nil || *after.Turn != (TurnState{ID: turn.id, Status: "completed"})) {
		after.State, after.Reason = Mismatch, "archived_completed_turn_mismatch"
	}
	if after.State == Observed && turn.id != "" && !turn.interrupted && (after.Turn == nil || after.Turn.ID != turn.id) {
		after.State, after.Reason = Mismatch, "archived_settled_turn_mismatch"
	}
	if after.State == Observed && reloadedTurn != nil && (after.Turn == nil || *after.Turn != *reloadedTurn) {
		after.State, after.Reason = Mismatch, "archived_reloaded_turn_mismatch"
	}
	return after, nil
}

func (before Inspection) canReloadTerminalWorker(expected archiveTurnConstraint) bool {
	return before.State == Unknown && before.archiveThreadNotLoaded &&
		before.Thread != nil && before.Thread.Status == "notLoaded" &&
		!before.Thread.Ephemeral && len(before.Thread.ActiveFlags) == 0 && before.Goal == nil &&
		before.Turn != nil && (before.Turn.Status == "completed" || before.Turn.Status == "interrupted") &&
		(expected.id == "" || before.Turn.ID == expected.id) &&
		(!expected.interrupted || before.Turn.Status == "interrupted") &&
		(!expected.completedOnly || before.Turn.Status == "completed")
}

// App Server can report a terminal turn while its background terminal view
// is unavailable until the thread is loaded. Reload only an exact, Goal-free
// terminal thread during an authorized disposition, then repeat quiescence checks.
func reloadTerminalWorker(client *rpcClient, workspace, threadID string, terminal TurnState, allowEmpty bool) Inspection {
	client.frameLimit = 2 * maxFrames
	var reply struct{ Thread pausedThreadMetadata }
	if err := client.call("thread/resume", map[string]any{"threadId": threadID, "excludeTurns": true}, &reply); err != nil {
		return Inspection{State: Unknown, Reason: "archive_thread_reload_unconfirmed"}
	}
	if !strings.EqualFold(reply.Thread.ID, threadID) || !reply.Thread.matchesWorkspace(workspace) || !reply.Thread.isIdlePersistentThread() {
		return Inspection{State: Mismatch, Reason: "archive_thread_reload_binding_mismatch"}
	}
	after := inspectQuiescentWorkerHistory(client, workspace, threadID, allowEmpty)
	if after.State == Observed && (after.Goal != nil || after.Turn == nil || *after.Turn != terminal) {
		after.State, after.Reason = Mismatch, "archive_thread_reload_history_mismatch"
	}
	return after
}

func inspectIdleWriterWithHistory(client *rpcClient, workspace, threadID string, completed bool) Inspection {
	before := inspectThread(client, workspace, threadID)
	if before.State != Observed {
		return before
	}
	if before.Thread.Ephemeral || (before.Thread.Status != "idle" && before.Thread.Status != "notLoaded") ||
		(before.Goal != nil && before.Goal.Status != "paused") {
		before.State, before.Reason = Mismatch, "archive_requires_idle_persistent_worker_with_paused_or_absent_goal"
		return before
	}
	return confirmArchiveTurnHistory(client, before, threadID, completed)
}

func inspectQuiescentWorker(client *rpcClient, workspace, threadID string) Inspection {
	return inspectQuiescentWorkerHistory(client, workspace, threadID, false)
}

func inspectQuiescentWorkerAllowEmpty(client *rpcClient, workspace, threadID string) Inspection {
	return inspectQuiescentWorkerHistory(client, workspace, threadID, true)
}

func inspectQuiescentWorkerHistory(client *rpcClient, workspace, threadID string, allowEmpty bool) Inspection {
	read := func() Inspection {
		if !allowEmpty {
			return inspectIdleWriterWithHistory(client, workspace, threadID, true)
		}
		observed := inspectThread(client, workspace, threadID)
		if observed.State != Observed || observed.Thread.Ephemeral || len(observed.Thread.ActiveFlags) != 0 ||
			(observed.Thread.Status != "idle" && observed.Thread.Status != "notLoaded") ||
			(observed.Goal != nil && observed.Goal.Status != "paused") {
			return Inspection{State: Mismatch, Reason: "snapshot_reviewer_not_idle_with_paused_goal"}
		}
		turn, err := readLatestTurn(client, threadID)
		if errors.Is(err, errUnmaterializedTurnList) {
			return Inspection{State: Unknown, Reason: "snapshot_reviewer_history_not_materialized"}
		}
		if err != nil || (turn != nil && turn.Status == "inProgress") {
			return Inspection{State: Unknown, Reason: "snapshot_reviewer_turn_unconfirmed"}
		}
		observed.Turn = turn
		return observed
	}
	before := read()
	if before.State != Observed {
		return before
	}
	if reason, notLoaded := readArchiveActivity(client, threadID); reason != "" {
		before.State, before.Reason, before.archiveThreadNotLoaded = Unknown, reason, notLoaded
		return before
	}
	if observed := noRelatedArchiveThreads(client, threadID); observed.State != Observed {
		return observed
	}
	if after := read(); after.State != Observed || (after.Goal == nil) != (before.Goal == nil) ||
		(after.Turn == nil) != (before.Turn == nil) ||
		(after.Turn != nil && *after.Turn != *before.Turn) {
		return Inspection{State: Unknown, Reason: "managed_writer_changed_during_quiescence_readback"}
	}
	return before
}

func noRelatedArchiveThreads(client *rpcClient, threadID string) Inspection {
	for _, key := range []string{"ancestorThreadId", "attachedToThreadId"} {
		var related struct {
			Data       []json.RawMessage
			NextCursor *string
		}
		if err := client.call("thread/list", map[string]any{key: threadID, "archived": false, "limit": 1}, &related); err != nil || related.Data == nil {
			return Inspection{State: Unknown, Reason: "native_archive_related_threads_unconfirmed"}
		}
		if len(related.Data) != 0 || related.NextCursor != nil {
			return Inspection{State: Mismatch, Reason: "native_archive_related_threads_outstanding"}
		}
	}
	return Inspection{State: Observed}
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

var errArchiveThreadNotLoaded = errors.New("native background-terminal listing requires a loaded thread")

func isArchiveThreadNotLoaded(raw json.RawMessage, threadID string) bool {
	var reply struct {
		Code    int
		Message string
	}
	return validTurnIdentifier(threadID) && json.Unmarshal(raw, &reply) == nil && reply.Code == -32600 &&
		(reply.Message == "thread not found" || reply.Message == "thread not found: "+threadID)
}

func outstandingArchiveActivity(client *rpcClient, threadID string) string {
	reason, _ := readArchiveActivity(client, threadID)
	return reason
}

func readArchiveActivity(client *rpcClient, threadID string) (reason string, notLoaded bool) {
	for _, check := range []struct{ method, unconfirmed string }{
		{"thread/queue/list", "native_archive_queue_unconfirmed"},
		{"thread/backgroundTerminals/list", "native_archive_background_terminals_unconfirmed"},
	} {
		var list struct {
			Data       []json.RawMessage
			NextCursor *string
		}
		if err := client.call(check.method, map[string]any{"threadId": threadID, "limit": 1}, &list); err != nil || list.Data == nil || len(list.Data) > 1 {
			return check.unconfirmed, errors.Is(err, errArchiveThreadNotLoaded)
		}
		if len(list.Data) != 0 || list.NextCursor != nil {
			return "native_archive_outstanding_activity", false
		}
	}
	return "", false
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
