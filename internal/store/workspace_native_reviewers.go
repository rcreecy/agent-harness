package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

type SnapshotReviewer struct {
	Workspace        Workspace
	TaskID           string
	RequestedVersion int
	TaskVersion      int
	Socket, Profile  string
	Archived         bool
	GoalCheckpoint   bool
	GoalAttempted    bool
	ArchiveTurnID    string
}

// RecordSnapshotReviewerNativeIdentity records the confirmed thread/start
// reply before requesting a Goal. It neither enrolls nor dispatches a worker.
func (s *Store) RecordSnapshotReviewerNativeIdentity(grant CoordinatorGrant, reservation, threadID string) error {
	if !nativequeue.ValidThreadID(threadID) || threadID == "00000000-0000-0000-0000-000000000000" {
		return errors.New("snapshot provisioning checkpoint requires an exact native thread UUID")
	}
	threadID = strings.ToLower(threadID)
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil || grant.SnapshotReviewerProfile == "" {
		return errors.New("snapshot provisioning checkpoint requires the active snapshot grant")
	}
	result, err := tx.Exec(`UPDATE native_worker_provisions SET native_session_id=?
		WHERE id=? AND project_id=? AND mission_id=? AND grant_version=? AND coordinator_session_id=?
		AND role='reviewer' AND state='PENDING' AND native_session_id IS NULL
		AND EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=native_worker_provisions.id
			AND r.socket_path=? AND r.profile_path=? AND r.archived=0)
		AND NOT EXISTS(SELECT 1 FROM sessions s WHERE lower(s.id)=?)`,
		threadID, reservation, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, grant.NativeSocket, grant.SnapshotReviewerProfile, threadID)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return errors.New("native thread identity already exists or its snapshot reservation changed")
	}
	if _, err := tx.Exec(`INSERT INTO snapshot_reviewer_goal_checkpoints(reservation_id,thread_id) VALUES(?,?)`, reservation, threadID); err != nil {
		return err
	}
	if err := insertMissionEvent(tx, grant.MissionID, "SNAPSHOT_REVIEWER_NATIVE_IDENTITY_RECORDED", map[string]any{
		"project_id": grant.ProjectID, "reservation_id": reservation, "native_session_id": threadID, "grant_version": grant.Version,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// ReserveSnapshotReviewerGoal spends the single paused-Goal write shared by
// initial provisioning and archive-only recovery. The dispatch lock must be
// held across this transition and the bounded App Server call.
func (s *Store) ReserveSnapshotReviewerGoal(grant CoordinatorGrant, reservation, threadID string) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	worker, route, err := snapshotReviewerForArchive(tx, grant, reservation)
	if err != nil {
		return false, err
	}
	if !route.GoalCheckpoint || route.Archived || worker.State == NativeWorkerObserved || worker.NativeSessionID != strings.ToLower(threadID) {
		return false, errors.New("snapshot Goal write requires the exact never-enrolled checkpointed thread")
	}
	result, err := tx.Exec(`UPDATE snapshot_reviewer_goal_checkpoints SET attempted_at=? WHERE reservation_id=? AND thread_id=? AND attempted_at IS NULL
		AND NOT EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts WHERE reservation_id=?)
		AND NOT EXISTS(SELECT 1 FROM sessions WHERE lower(id)=?)
		AND NOT EXISTS(SELECT 1 FROM assignments WHERE lower(session_id)=?)`,
		time.Now().UTC().Format(time.RFC3339Nano), reservation, worker.NativeSessionID, reservation, worker.NativeSessionID, worker.NativeSessionID)
	if err != nil {
		return false, err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return false, err
	}
	if err := insertMissionEvent(tx, grant.MissionID, "SNAPSHOT_REVIEWER_GOAL_WRITE_RESERVED", map[string]any{
		"project_id": grant.ProjectID, "reservation_id": reservation, "native_session_id": worker.NativeSessionID, "grant_version": grant.Version,
	}); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// SnapshotReviewerForArchive recovers the originally bound runtime even
// across grant replacement. Archive authority is checked for each mutation.
func (s *Store) SnapshotReviewerForArchive(grant CoordinatorGrant, reservation string) (NativeWorkerReservation, SnapshotReviewer, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, SnapshotReviewer{}, err
	}
	defer tx.Rollback()
	return snapshotReviewerForArchive(tx, grant, reservation)
}

func snapshotReviewerForArchive(tx *sql.Tx, grant CoordinatorGrant, reservation string) (NativeWorkerReservation, SnapshotReviewer, error) {
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return NativeWorkerReservation{}, SnapshotReviewer{}, err
	}
	item, err := readNativeWorker(tx.QueryRow("SELECT "+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE id=? AND project_id=? AND mission_id=? AND role='reviewer' AND native_session_id IS NOT NULL
		AND state IN ('PENDING','OBSERVED','UNKNOWN','RECONCILED_UNKNOWN')`, reservation, grant.ProjectID, grant.MissionID))
	if err != nil {
		return item, SnapshotReviewer{}, err
	}
	route, found, err := readSnapshotReviewer(tx, reservation)
	if err != nil || !found || grant.SnapshotReviewerProfile == "" || route.Profile != grant.SnapshotReviewerProfile || route.Socket != grant.NativeSocket {
		return item, SnapshotReviewer{}, errors.New("snapshot reviewer archive requires the same explicitly delegated private runtime")
	}
	item.WorkspaceID = route.Workspace.ID
	if err := tx.QueryRow(`SELECT count(*)>0,count(attempted_at)>0 FROM snapshot_reviewer_goal_checkpoints WHERE reservation_id=? AND thread_id=?`,
		reservation, item.NativeSessionID).Scan(&route.GoalCheckpoint, &route.GoalAttempted); err != nil {
		return item, route, err
	}
	var settled bool
	err = tx.QueryRow(nativeDirectiveBindings+`SELECT
		NOT EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=?1 AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		AND NOT EXISTS(SELECT 1 FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id
			WHERE a.session_id=?1 AND d.state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN'))
		AND NOT EXISTS(SELECT 1 FROM native_turn_interrupts i WHERE i.project_id=?2 AND i.session_id=?1 AND `+openNativeInterrupts+`)`,
		item.NativeSessionID, grant.ProjectID).Scan(&settled)
	if err != nil || !settled {
		return item, route, errors.New("settle the snapshot reviewer's assignment and native directives before archive")
	}
	goal, err := unresolvedNativeGoalEffect(tx, grant.ProjectID, "", item.NativeSessionID)
	if err != nil || goal {
		return item, route, errors.New("settle the snapshot reviewer's native Goal before archive")
	}
	if !route.Archived {
		route.ArchiveTurnID, err = snapshotArchiveTurn(tx, item)
		if err != nil {
			return item, route, err
		}
	}
	return item, route, nil
}

func snapshotArchiveTurn(tx *sql.Tx, worker NativeWorkerReservation) (string, error) {
	assignment := core.Assignment{SessionID: worker.NativeSessionID}
	var started, settled, outbox string
	err := tx.QueryRow(`SELECT COALESCE(f.started_turn_id,''),COALESCE(f.settled_turn_id,f.started_turn_id,''),COALESCE(f.outbox_id,''),
		COALESCE(a.id,''),COALESCE(a.task_id,''),COALESCE(a.generation,0)
		FROM fresh_writer_contexts f JOIN workspace_native_reviewers r ON r.reservation_id=f.reservation_id
		LEFT JOIN assignments a ON a.id=r.assignment_id AND a.task_id=r.task_id AND a.session_id=? AND a.generation=f.generation
		WHERE f.reservation_id=? AND (f.settled_turn_id IS NOT NULL OR (a.state='RELEASED' AND EXISTS(
			SELECT 1 FROM coordinator_worktree_requests c JOIN tasks t ON t.id=a.task_id AND t.mission_id=c.mission_id
				AND t.generation=a.generation AND t.state='ACCEPTED'
			WHERE c.workspace_id=r.workspace_id AND c.project_id=? AND c.mission_id=?)))`,
		worker.NativeSessionID, worker.ID, worker.ProjectID, worker.MissionID).
		Scan(&started, &settled, &outbox, &assignment.ID, &assignment.TaskID, &assignment.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	directive, state, err := readDirectiveBinding(tx, outbox)
	if err != nil || assignment.ID == "" || !nativequeue.ValidThreadID(started) || settled != started ||
		!directive.matches(worker.ProjectID, assignment) || directive.ReceiptKind != "native_turn" ||
		directive.QueuedMessageID != started || state != "DELIVERED" {
		return "", errors.New("settled snapshot reviewer archive requires its original delivered native turn")
	}
	return started, nil
}

func (s *Store) ReserveSnapshotReviewerArchive(grant CoordinatorGrant, reservation string, alreadyArchived bool) (bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	_, route, err := snapshotReviewerForArchive(tx, grant, reservation)
	if err != nil || route.Archived {
		return false, err
	}
	if alreadyArchived {
		var recorded bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts WHERE reservation_id=?)`, reservation).Scan(&recorded); err != nil {
			return false, err
		}
		if !recorded {
			return false, errors.New("an externally archived snapshot reviewer has no verified Harness archive attempt")
		}
		return false, nil
	}
	result, err := tx.Exec(`INSERT INTO snapshot_reviewer_archive_attempts(reservation_id,requested_at) VALUES(?,?)
		ON CONFLICT(reservation_id) DO NOTHING`, reservation, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	return count == 1, tx.Commit()
}

func (s *Store) FinishSnapshotReviewerArchive(grant CoordinatorGrant, reservation string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	worker, route, err := snapshotReviewerForArchive(tx, grant, reservation)
	if err != nil || route.Archived {
		return err
	}
	change, err := tx.Exec(`UPDATE workspace_native_reviewers SET archived=1 WHERE reservation_id=? AND archived=0
		AND EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts a WHERE a.reservation_id=?)`, reservation, reservation)
	if err != nil {
		return err
	}
	if count, err := change.RowsAffected(); err != nil || count != 1 {
		return errors.New("snapshot reviewer has no recorded archive attempt")
	}
	if worker.State == NativeWorkerObserved {
		if _, err := tx.Exec(`UPDATE sessions SET status='RETIRED' WHERE id=? AND project_id=? AND role='reviewer'`,
			worker.NativeSessionID, grant.ProjectID); err != nil {
			return err
		}
	}
	if worker.State == NativeWorkerPending || worker.State == NativeWorkerUnknown {
		if _, err := tx.Exec(`UPDATE native_worker_provisions SET state='RECONCILED_UNKNOWN',finished_at=? WHERE id=?`,
			time.Now().UTC().Format(time.RFC3339Nano), reservation); err != nil {
			return err
		}
	}
	if err := insertMissionEvent(tx, grant.MissionID, "SNAPSHOT_REVIEWER_ARCHIVED", map[string]any{
		"project_id": grant.ProjectID, "workspace_id": route.Workspace.ID, "reservation_id": reservation, "grant_version": grant.Version,
		"native_turn_id": route.ArchiveTurnID,
	}); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ReplaySnapshotReviewer(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, bool, error) {
	return s.replaySnapshotReviewer(grant, request, workspace, task, version, false)
}

func (s *Store) ReplayFreshSnapshotReviewer(grant CoordinatorGrant, request, workspace, task string, version int) (NativeWorkerReservation, bool, error) {
	return s.replaySnapshotReviewer(grant, request, workspace, task, version, true)
}

func (s *Store) replaySnapshotReviewer(grant CoordinatorGrant, request, workspace, task string, version int, fresh bool) (NativeWorkerReservation, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, false, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil || grant.SnapshotReviewerProfile == "" {
		return NativeWorkerReservation{}, false, errors.New("snapshot reviewer replay requires current delegation")
	}
	item, err := readNativeWorker(tx.QueryRow("SELECT "+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, request))
	if errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, false, nil
	}
	if err != nil {
		return NativeWorkerReservation{}, false, err
	}
	if err := requireExecutionRequestMode(tx, item.ID, fresh); err != nil {
		return NativeWorkerReservation{}, false, err
	}
	reviewer, found, err := readSnapshotReviewer(tx, item.ID)
	if err != nil || !found || reviewer.Workspace.ID != workspace || reviewer.TaskID != task || reviewer.RequestedVersion != version {
		return NativeWorkerReservation{}, false, errors.New("snapshot reviewer request is already bound to different inputs")
	}
	item.WorkspaceID = workspace
	return item, true, nil
}

func readSnapshotReviewer(db interface{ QueryRow(string, ...any) *sql.Row }, reservation string) (SnapshotReviewer, bool, error) {
	var binding SnapshotReviewer
	var workspaceID string
	err := db.QueryRow(`SELECT workspace_id,task_id,requested_version,task_version,socket_path,profile_path,archived
		FROM workspace_native_reviewers WHERE reservation_id=?`, reservation).
		Scan(&workspaceID, &binding.TaskID, &binding.RequestedVersion, &binding.TaskVersion, &binding.Socket, &binding.Profile, &binding.Archived)
	if errors.Is(err, sql.ErrNoRows) {
		return binding, false, nil
	}
	if err != nil {
		return binding, false, err
	}
	binding.Workspace, err = scanWorkspace(db.QueryRow("SELECT "+workspaceColumns+" FROM workspaces WHERE id=?", workspaceID))
	return binding, err == nil, err
}

func (s *Store) NativeReviewerWorkspace(grant CoordinatorGrant, session string) (SnapshotReviewer, bool, error) {
	var reservation string
	err := s.db.QueryRow(`SELECT id FROM native_worker_provisions WHERE native_session_id=? AND project_id=? AND mission_id=?
		AND grant_version=? AND coordinator_session_id=? AND role='reviewer' AND state='OBSERVED'`,
		session, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&reservation)
	if errors.Is(err, sql.ErrNoRows) {
		return SnapshotReviewer{}, false, nil
	}
	if err != nil {
		return SnapshotReviewer{}, false, err
	}
	return readSnapshotReviewer(s.db, reservation)
}

func reserveSnapshotReviewer(tx *sql.Tx, grant CoordinatorGrant, reservation, workspace, task string, version int, fresh bool) error {
	if err := requireTeamNativeDispatch(tx, task); err != nil {
		return err
	}
	if err := requireTaskDispatchAvailable(tx, task); err != nil {
		return err
	}
	stage, _, err := readTaskTeamStage(tx, task)
	if err != nil {
		return err
	}
	if stage != nil && stage.MaxReviewRepairs != 0 {
		return errors.New("snapshot reviewer route is unavailable for stages that require native review repair")
	}
	if !fresh {
		var repair bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests r
			JOIN workspace_artifact_captures c ON c.workspace_id=r.source_workspace_id JOIN capture_repairs repair ON repair.task_id=c.task_id
			WHERE r.workspace_id=? AND r.review_task_id=?)`, workspace, task).Scan(&repair); err != nil {
			return err
		}
		var accessRetry bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_task_repairs r WHERE r.task_id=?
 AND json_extract(r.response,'$.snapshot_id')=? AND `+isReviewRepair+`)`, task, workspace).Scan(&accessRetry); err != nil {
			return err
		}
		if repair || accessRetry {
			return errors.New("a repaired capture or access retry requires a fresh snapshot reviewer")
		}
	}
	result, err := tx.Exec(`INSERT INTO workspace_native_reviewers(reservation_id,workspace_id,task_id,requested_version,task_version,socket_path,profile_path)
		SELECT ?,w.id,t.id,t.version,t.version,?,? FROM workspaces w
		JOIN tasks t ON t.id=? AND t.mission_id=w.mission_id
		WHERE w.id=? AND w.project_id=? AND w.mission_id=? AND w.strategy='READ_ONLY_SNAPSHOT' AND w.state='READY' AND w.admin_id<>''
		AND t.version=? AND t.state IN ('READY','PENDING') AND t.required_role='reviewer' AND t.required_gate='INDEPENDENT_REVIEW' AND t.native_required=1
		AND COALESCE(w.workstream_id,'')=COALESCE((SELECT w2.workstream_id FROM task_workstreams w2 WHERE w2.task_id=t.id),'')
	AND NOT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests r WHERE r.workspace_id=w.id AND r.review_task_id<>t.id)
	AND (NOT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests r WHERE r.review_task_id=t.id)
		OR EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests r WHERE r.review_task_id=t.id AND r.workspace_id=w.id))
		AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers other JOIN native_worker_provisions p ON p.id=other.reservation_id
			WHERE (other.workspace_id=w.id OR other.task_id=t.id) AND p.state<>'FAILED_DEFINITE' AND other.archived=0)
 AND NOT EXISTS(SELECT 1 FROM native_task_repairs r JOIN workspace_native_reviewers attempt ON attempt.task_id=r.task_id
 WHERE r.task_id=t.id AND r.generation=t.generation AND json_extract(r.response,'$.snapshot_id')=w.id AND `+isReviewRepair+`
 AND attempt.requested_version>r.expected_version)`,
		reservation, grant.NativeSocket, grant.SnapshotReviewerProfile, task, workspace, grant.ProjectID, grant.MissionID, version)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("snapshot reviewer requires the exact unbound ready snapshot and native review task version in the same workstream")
	}
	return nil
}

// Use both predicates in advisory selection, then recheck and attach inside
// the actual assignment transaction.
const snapshotReviewerRoute = `(NOT EXISTS(SELECT 1 FROM workspace_native_reviewers sr WHERE sr.reservation_id=p.id)
	OR EXISTS(SELECT 1 FROM workspace_native_reviewers sr JOIN workspaces sw ON sw.id=sr.workspace_id
		WHERE sr.reservation_id=p.id AND sr.task_id=t.id AND sr.task_version=t.version AND sr.assignment_id IS NULL
		AND sr.archived=0 AND sw.state='READY' AND sw.strategy='READ_ONLY_SNAPSHOT'
		AND NOT EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts a WHERE a.reservation_id=sr.reservation_id)))
	AND (NOT EXISTS(SELECT 1 FROM workspace_native_reviewers pinned WHERE pinned.task_id=t.id)
		AND NOT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests r WHERE r.review_task_id=t.id)
		OR EXISTS(SELECT 1 FROM workspace_native_reviewers own WHERE own.task_id=t.id AND own.reservation_id=p.id))`

func attachSnapshotReviewerAssignment(tx *sql.Tx, grant *CoordinatorGrant, assignment core.Assignment, version int) error {
	var reservation string
	var required bool
	err := tx.QueryRow(`SELECT COALESCE((SELECT sr.reservation_id FROM workspace_native_reviewers sr
		JOIN native_worker_provisions p ON p.id=sr.reservation_id WHERE p.native_session_id=?),''),
		(EXISTS(SELECT 1 FROM workspace_native_reviewers sr WHERE sr.task_id=?2)
		OR EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests r WHERE r.review_task_id=?2))`,
		assignment.SessionID, assignment.TaskID).Scan(&reservation, &required)
	if err != nil {
		return err
	}
	if reservation == "" && !required {
		return nil
	}
	if grant == nil || grant.SnapshotReviewerProfile == "" || reservation == "" {
		return errors.New("review task requires its delegated snapshot reviewer")
	}
	result, err := tx.Exec(`UPDATE workspace_native_reviewers SET assignment_id=? WHERE reservation_id=? AND task_id=? AND task_version=?
		AND assignment_id IS NULL AND archived=0 AND socket_path=? AND profile_path=?
		AND NOT EXISTS(SELECT 1 FROM snapshot_reviewer_archive_attempts a WHERE a.reservation_id=workspace_native_reviewers.reservation_id)
		AND EXISTS(SELECT 1 FROM workspaces w WHERE w.id=workspace_native_reviewers.workspace_id AND w.state='READY' AND w.strategy='READ_ONLY_SNAPSHOT')`,
		assignment.ID, reservation, assignment.TaskID, version, grant.NativeSocket, grant.SnapshotReviewerProfile)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("snapshot reviewer can only claim its reserved task version once")
	}
	return nil
}

const snapshotCleanupObligation = `EXISTS(SELECT 1 FROM workspace_native_reviewers sr JOIN native_worker_provisions p ON p.id=sr.reservation_id
	WHERE sr.workspace_id=w.id AND p.state<>'FAILED_DEFINITE' AND sr.archived=0)`
