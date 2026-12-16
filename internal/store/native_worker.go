package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"agent-harness/internal/core"
	"agent-harness/internal/nativequeue"
)

const (
	NativeWorkerPending        = "PENDING"
	NativeWorkerObserved       = "OBSERVED"
	NativeWorkerUnknown        = "UNKNOWN"
	NativeWorkerFailedDefinite = "FAILED_DEFINITE"
	NativeWorkerReconciled     = "RECONCILED_UNKNOWN"
)

const nativeWorkerColumns = `id, project_id, mission_id, grant_version, coordinator_session_id,
	request_id, role, state, native_session_id, created_at, finished_at`

const nativeWorkerReadbackLimit = 10
const nativeWorkerAttemptLimit = 4
const MaxNativeWorkerProvisionAttempts = 64

func validNativeWorkerProvisionBudget(grant CoordinatorGrant) bool {
	return grant.MaxProvisionAttempts == 0 || (grant.MaxProvisionAttempts >= 1 &&
		grant.MaxProvisionAttempts <= MaxNativeWorkerProvisionAttempts && validWorkspaceWriterGrant(grant) && grant.NativeSocket != "")
}

func nativeWorkerProvisionLimit(grant CoordinatorGrant) int {
	if grant.MaxProvisionAttempts == 0 {
		return nativeWorkerAttemptLimit
	}
	return grant.MaxProvisionAttempts
}

const countNativeWorkerAttempts = `SELECT count(*) FROM native_worker_provisions p
	LEFT JOIN workspace_writer_runtime_routes r ON r.reservation_id=p.id
	WHERE p.project_id=? AND p.mission_id=? AND COALESCE(r.provision_grant_version,p.grant_version)=?`

type NativeWorkerProvisionBudget struct {
	Limit     int `json:"limit"`
	Used      int `json:"used"`
	Remaining int `json:"remaining"`
}

func (s *Store) CoordinatorNativeWorkerProvisionBudget(grant CoordinatorGrant) (NativeWorkerProvisionBudget, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerProvisionBudget{}, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil {
		return NativeWorkerProvisionBudget{}, err
	}
	budget := NativeWorkerProvisionBudget{Limit: nativeWorkerProvisionLimit(grant)}
	if err := tx.QueryRow(countNativeWorkerAttempts, grant.ProjectID, grant.MissionID, grant.Version).Scan(&budget.Used); err != nil {
		return NativeWorkerProvisionBudget{}, err
	}
	budget.Remaining = max(0, budget.Limit-budget.Used)
	return budget, nil
}

// These predicates are shared by advisory selection and the atomic native
// claim. The session row is named s by the surrounding query.
const noUnresolvedNativeGoalForRoute = `NOT EXISTS(SELECT 1 FROM idempotency original
	WHERE original.scope='` + nativeGoalPauseScope + `'||s.project_id AND ` + uncertainNativeGoalSQL + `
	AND json_extract(original.response,'$.session_id')=lower(s.id)
	AND NOT EXISTS(SELECT 1 FROM events e WHERE ` + nativeGoalDispositionMatch + `))`

const knownSocketNativeWorker = `p.native_session_id=lower(s.id) AND p.state='OBSERVED'`
const observedNativeWorkerBinding = knownSocketNativeWorker + ` AND p.project_id=s.project_id AND p.native_session_id=s.id AND p.role=s.role
	AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements wr WHERE wr.reservation_id=p.id)`
const noSocketNativeWorker = `NOT EXISTS(SELECT 1 FROM native_worker_provisions p WHERE ` + knownSocketNativeWorker + `)
	AND NOT EXISTS(SELECT 1 FROM snapshot_reviewer_goal_checkpoints c WHERE c.thread_id=lower(s.id))`

var errNativeWorkerRequiresDispatch = errors.New("provisioned native worker requires a delegated task directive")

func requireCooperativeClaimSession(tx *sql.Tx, projectID, sessionID string) error {
	var cooperative bool
	if err := tx.QueryRow(`SELECT `+noSocketNativeWorker+` FROM sessions s WHERE s.id=? AND s.project_id=?`,
		sessionID, projectID).Scan(&cooperative); err != nil {
		return err
	}
	if !cooperative {
		return errNativeWorkerRequiresDispatch
	}
	return nil
}

func nativeGrantVersion(grant *CoordinatorGrant) int {
	if grant != nil && grant.NativeSocket != "" {
		return grant.Version
	}
	return 0
}

// UnassignedBoundNativeWorkers returns the bounded pool observed by the runtime
// delegated in this grant. Current activity is checked by the actuator.
func (s *Store) UnassignedBoundNativeWorkers(grant CoordinatorGrant, role string) ([]string, error) {
	return unassignedBoundNativeWorkers(s.db, grant, role, "")
}

func (s *Store) UnassignedBoundNativeWorkersForTask(grant CoordinatorGrant, role, taskID string) ([]string, error) {
	return unassignedBoundNativeWorkers(s.db, grant, role, taskID)
}

func unassignedBoundNativeWorkers(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, grant CoordinatorGrant, role, taskID string) ([]string, error) {
	rows, err := db.Query(`SELECT s.id FROM sessions s JOIN native_worker_provisions p ON `+observedNativeWorkerBinding+`
		WHERE s.project_id=?1 AND s.role=?2 AND s.status='ENROLLED' AND p.mission_id=?3 AND p.grant_version=?4 AND p.coordinator_session_id=?5
		AND `+noUnresolvedNativeGoalForRoute+`
		AND `+noUnresolvedNativeInterruptForRoute+`
		AND `+noWorkerDispatchHold+`
		AND NOT EXISTS(SELECT 1 FROM fresh_writer_contexts f WHERE f.reservation_id=p.id)
		AND `+fmt.Sprintf(noPriorRejectedReviewer, "?7")+`
		AND (?7='' OR EXISTS(SELECT 1 FROM tasks t WHERE t.id=?7 AND `+snapshotReviewerRoute+`))
		AND (?7<>'' OR NOT EXISTS(SELECT 1 FROM workspace_native_reviewers sr WHERE sr.reservation_id=p.id))
		AND ((?6=0 AND NOT EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.reservation_id=p.id))
			OR (?6=1 AND (s.role<>'implementation' OR EXISTS(SELECT 1 FROM workspace_native_writers ww
				JOIN workspaces w ON w.id=ww.workspace_id JOIN tasks t ON t.id=ww.task_id
				WHERE ww.reservation_id=p.id AND t.id=?7 AND ww.task_version=t.version AND ww.assignment_id IS NULL AND w.state='READY'))))
		AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.session_id=s.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		ORDER BY s.created_at,s.id LIMIT ?8`, grant.ProjectID, role, grant.MissionID, grant.Version, grant.SessionID,
		grant.WorkspaceWriters, taskID, NativeRouteWorkerLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pool []string
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			return nil, err
		}
		pool = append(pool, session)
	}
	return pool, rows.Err()
}

// NativeWorkerReservation records one authorized provisioning attempt. Fresh
// only identifies the first durable reservation, not successful provisioning.
type NativeWorkerReservation struct {
	ID                            string `json:"reservation_id"`
	ProjectID                     string `json:"project_id"`
	MissionID                     string `json:"mission_id"`
	GrantVersion                  int    `json:"grant_version"`
	CoordinatorSessionID          string `json:"coordinator_session_id"`
	RequestID                     string `json:"request_id"`
	Role                          string `json:"role"`
	State                         string `json:"state"`
	NativeSessionID               string `json:"native_session_id,omitempty"`
	WorkspaceID                   string `json:"workspace_id,omitempty"`
	ProvisionGrantVersion         int    `json:"provision_grant_version,omitempty"`
	ProvisionCoordinatorSessionID string `json:"provision_coordinator_session_id,omitempty"`
	CreatedAt                     string `json:"created_at"`
	FinishedAt                    string `json:"finished_at,omitempty"`
	Fresh                         bool   `json:"fresh"`
}

type NativeWorkerRequest struct {
	NativeWorkerReservation
	UnclaimedFresh *FreshUnclaimedLaunch `json:"unclaimed_fresh,omitempty"`
}

// CoordinatorNativeWorker returns one scoped allocation and its current local
// registration. It only enables native readback under the original grant.
func (s *Store) CoordinatorNativeWorker(grant CoordinatorGrant, reservationID string) (NativeWorkerReservation, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.CoordinatorNativeWorkerWithContext(ctx, grant, reservationID)
}

func (s *Store) CoordinatorNativeWorkerWithContext(ctx context.Context, grant CoordinatorGrant, reservationID string) (NativeWorkerReservation, string, error) {
	if err := validateCoordinatorIdentifier("reservation", reservationID); err != nil {
		return NativeWorkerReservation{}, "", err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return NativeWorkerReservation{}, "", err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return NativeWorkerReservation{}, "", err
	}
	if grant.NativeSocket == "" {
		return NativeWorkerReservation{}, "", errors.New("coordinator grant has no delegated native runtime")
	}
	item, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE id=? AND project_id=? AND mission_id=? AND grant_version=? AND coordinator_session_id=?`,
		reservationID, grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID))
	if errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, "", errors.New("worker reservation is outside the current runtime grant")
	}
	if err != nil {
		return NativeWorkerReservation{}, "", err
	}
	if err := loadNativeWorkerWorkspace(tx, &item); err != nil {
		return item, "", err
	}
	if item.State != NativeWorkerObserved {
		return item, "UNCONFIRMED", nil
	}
	var status string
	err = tx.QueryRow(`SELECT status FROM sessions WHERE id=? AND project_id=? AND role=?`,
		item.NativeSessionID, item.ProjectID, item.Role).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return item, "MISMATCH", nil
	}
	return item, status, err
}

// CoordinatorNativeWorkerRequests prioritizes fresh pre-assignment obligations
// over recent provisions. Readback never authorizes another attempt.
func (s *Store) CoordinatorNativeWorkerRequests(grant CoordinatorGrant) ([]NativeWorkerRequest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+nativeWorkerColumns+` FROM native_worker_provisions p
		WHERE project_id=? AND mission_id=? ORDER BY EXISTS(
			SELECT 1 FROM fresh_writer_contexts f WHERE f.reservation_id=p.id AND f.outbox_id IS NULL
			AND p.state<>'FAILED_DEFINITE'
			AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=p.id AND r.archived=1)
			AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r WHERE r.reservation_id=p.id AND r.finished_at IS NOT NULL)
		) DESC,rtrim(created_at,'Z') DESC,id DESC LIMIT ?`,
		grant.ProjectID, grant.MissionID, nativeWorkerReadbackLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]NativeWorkerRequest, 0, nativeWorkerReadbackLimit)
	for rows.Next() {
		item, err := readNativeWorker(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, NativeWorkerRequest{NativeWorkerReservation: item})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range result {
		item := &result[i].NativeWorkerReservation
		if err := loadNativeWorkerWorkspace(tx, item); err != nil {
			return nil, err
		}
		if item.WorkspaceID != "" && item.State != NativeWorkerFailedDefinite {
			result[i].UnclaimedFresh, err = readUnclaimedFreshLaunch(tx, grant, mission, *item)
			if err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

func (s *Store) unresolvedNativeProvisionItems(projectID string) ([]NativeWorkerReservation, error) {
	rows, err := s.db.Query(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions WHERE project_id=?
		AND state IN ('PENDING','UNKNOWN') ORDER BY created_at,id LIMIT ?`, projectID, nativeWorkerReadbackLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []NativeWorkerReservation{}
	for rows.Next() {
		item, err := readNativeWorker(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ReserveNativeWorker reserves one attempt in the granted project and mission.
// A request replay, including after coordinator replacement, never permits a
// second native attempt. The actuator holds its dispatch lock across the first
// reservation, native observation, and finish.
func (s *Store) ReserveNativeWorker(grant CoordinatorGrant, requestID, role string) (NativeWorkerReservation, error) {
	return s.reserveNativeWorker(grant, requestID, role, "", "", 0, false)
}

func (s *Store) ReserveWorkspaceWriter(grant CoordinatorGrant, requestID, workspaceID, taskID string, version int) (NativeWorkerReservation, error) {
	if !validWorkspaceWriterGrant(grant) || validateCoordinatorIdentifier("workspace", workspaceID) != nil ||
		validateCoordinatorIdentifier("task", taskID) != nil || version < 1 {
		return NativeWorkerReservation{}, errors.New("workspace writer requires explicit delegation, workspace, task and task version")
	}
	return s.reserveNativeWorker(grant, requestID, core.RoleImplementation, workspaceID, taskID, version, false)
}

func (s *Store) ReserveSnapshotReviewer(grant CoordinatorGrant, requestID, workspaceID, taskID string, version int) (NativeWorkerReservation, error) {
	return s.reserveManagedSnapshotReviewer(grant, requestID, workspaceID, taskID, version, false)
}

func (s *Store) ReserveFreshSnapshotReviewer(grant CoordinatorGrant, requestID, workspaceID, taskID string, version int) (NativeWorkerReservation, error) {
	return s.reserveManagedSnapshotReviewer(grant, requestID, workspaceID, taskID, version, true)
}

func (s *Store) reserveManagedSnapshotReviewer(grant CoordinatorGrant, requestID, workspaceID, taskID string, version int, fresh bool) (NativeWorkerReservation, error) {
	if grant.SnapshotReviewerProfile == "" || validateCoordinatorIdentifier("workspace", workspaceID) != nil ||
		validateCoordinatorIdentifier("task", taskID) != nil || version < 1 {
		return NativeWorkerReservation{}, errors.New("snapshot reviewer requires explicit delegation, workspace, task and task version")
	}
	return s.reserveNativeWorker(grant, requestID, core.RoleReviewer, workspaceID, taskID, version, fresh)
}

func (s *Store) reserveNativeWorker(grant CoordinatorGrant, requestID, role, workspaceID, taskID string, version int, fresh bool) (NativeWorkerReservation, error) {
	if err := validateCoordinatorIdentifier("request", requestID); err != nil {
		return NativeWorkerReservation{}, err
	}
	role, err := core.NormalizeRole(role)
	if err != nil || role == core.RoleCoordinator {
		return NativeWorkerReservation{}, errors.New("native provisioning requires a supported worker role")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil {
		return NativeWorkerReservation{}, err
	}
	if role == core.RoleImplementation && grant.WorkspaceWriters != (workspaceID != "") {
		return NativeWorkerReservation{}, errors.New("implementation provisioning must use the granted checkout route")
	}
	previous, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, requestID))
	if err == nil {
		if err := requireExecutionRequestMode(tx, previous.ID, fresh); err != nil {
			return NativeWorkerReservation{}, err
		}
		if previous.Role != role {
			return NativeWorkerReservation{}, errors.New("native provisioning request is already bound to a different worker role")
		}
		if role == core.RoleReviewer {
			item, bound, err := readSnapshotReviewer(tx, previous.ID)
			if err != nil || bound != (workspaceID != "") ||
				(bound && (item.Workspace.ID != workspaceID || item.TaskID != taskID || item.RequestedVersion != version)) {
				return NativeWorkerReservation{}, errors.New("provisioning request is already bound to different snapshot inputs")
			}
			previous.WorkspaceID = item.Workspace.ID
			return previous, nil
		}
		item, bound, err := readWorkspaceWriter(tx, previous.ID)
		if err != nil || bound != (workspaceID != "") ||
			(bound && (item.Workspace.ID != workspaceID || item.TaskID != taskID || item.RequestedVersion != version)) {
			return NativeWorkerReservation{}, errors.New("provisioning request is already bound to different workspace inputs")
		}
		previous.WorkspaceID = item.Workspace.ID
		if err := loadWorkerProvisionAuthority(tx, &previous); err != nil {
			return NativeWorkerReservation{}, err
		}
		return previous, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, err
	}
	var mode string
	var unresolved bool
	var attempts int
	if err := tx.QueryRow(`SELECT (SELECT value FROM runtime_state WHERE key='dispatch_mode'),
		EXISTS(SELECT 1 FROM native_worker_provisions p WHERE project_id=? AND mission_id=? AND state IN ('PENDING','UNKNOWN')
			AND NOT EXISTS(SELECT 1 FROM workspace_native_writers w WHERE w.reservation_id=p.id)
			AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=p.id)),
		(`+countNativeWorkerAttempts+`)`,
		grant.ProjectID, grant.MissionID, grant.ProjectID, grant.MissionID, grant.Version).Scan(&mode, &unresolved, &attempts); err != nil {
		return NativeWorkerReservation{}, err
	}
	if mode != "ENABLED" {
		return NativeWorkerReservation{}, errors.New("native worker provisioning requires enabled runtime dispatch")
	}
	if role == core.RoleImplementation && grant.WritableCodexProfile != "" && workspaceID == "" {
		var existing, occupied, workspaceWriters bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM writable_worker_fences WHERE project_id=?),
			EXISTS(SELECT 1 FROM assignments a JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id
			WHERE m.project_id=? AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')),
			EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
			WHERE p.project_id=? AND p.state<>'FAILED_DEFINITE')`,
			grant.ProjectID, grant.ProjectID, grant.ProjectID).Scan(&existing, &occupied, &workspaceWriters); err != nil {
			return NativeWorkerReservation{}, err
		}
		if existing {
			return NativeWorkerReservation{}, errors.New("a writable worker allocation already exists for this project")
		}
		if occupied {
			return NativeWorkerReservation{}, errors.New("settle existing project assignments before allocating its isolated writable worker")
		}
		if workspaceWriters {
			return NativeWorkerReservation{}, errors.New("settle managed worktree writers before allocating a primary checkout writer")
		}
	}
	if unresolved && !(role == core.RoleReviewer && workspaceID != "") {
		return NativeWorkerReservation{}, errors.New("reconcile the outstanding native worker provisioning attempt before requesting another")
	}
	if attempts >= nativeWorkerProvisionLimit(grant) {
		return NativeWorkerReservation{}, errors.New("native worker provisioning attempt budget exhausted for this grant")
	}
	if role == core.RoleReviewer && workspaceID == "" && grant.MaxProvisionAttempts > NativeRouteWorkerLimit {
		var enrolled int
		err := tx.QueryRow(`SELECT count(*) FROM native_worker_provisions p
			JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role=p.role AND s.status='ENROLLED'
			WHERE p.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.role='reviewer' AND p.state='OBSERVED'
			AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=p.id)`,
			grant.ProjectID, grant.MissionID, grant.Version).Scan(&enrolled)
		if err != nil {
			return NativeWorkerReservation{}, err
		}
		if enrolled >= NativeRouteWorkerLimit {
			return NativeWorkerReservation{}, errors.New("retire an idle general reviewer before allocating another in this grant")
		}
	}
	if workspaceID != "" && !fresh {
		if err := requireLegacyRuntimeProfile(tx, taskID); err != nil {
			return NativeWorkerReservation{}, err
		}
	}
	reservation := NativeWorkerReservation{ID: core.NewID(), ProjectID: grant.ProjectID, MissionID: grant.MissionID,
		GrantVersion: grant.Version, CoordinatorSessionID: grant.SessionID, RequestID: requestID, Role: role,
		State: NativeWorkerPending, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if _, err := tx.Exec(`INSERT INTO native_worker_provisions(id,project_id,mission_id,grant_version,coordinator_session_id,request_id,role,state,created_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, reservation.ID, reservation.ProjectID, reservation.MissionID, reservation.GrantVersion,
		reservation.CoordinatorSessionID, requestID, role, reservation.State, reservation.CreatedAt); err != nil {
		return NativeWorkerReservation{}, err
	}
	if workspaceID != "" && role == core.RoleReviewer {
		if err := reserveSnapshotReviewer(tx, grant, reservation.ID, workspaceID, taskID, version, fresh); err != nil {
			return NativeWorkerReservation{}, err
		}
		reservation.WorkspaceID = workspaceID
	} else if workspaceID != "" {
		if err := reserveWorkspaceWriter(tx, grant, reservation.ID, workspaceID, taskID, version); err != nil {
			return NativeWorkerReservation{}, err
		}
		reservation.WorkspaceID = workspaceID
		reservation.ProvisionGrantVersion, reservation.ProvisionCoordinatorSessionID = grant.Version, grant.SessionID
	} else if role == core.RoleImplementation && grant.WritableCodexProfile != "" {
		if _, err := tx.Exec(`INSERT INTO writable_worker_fences(project_id,reservation_id) VALUES(?,?)`, grant.ProjectID, reservation.ID); err != nil {
			return NativeWorkerReservation{}, err
		}
	}
	if fresh {
		if err := reserveFreshExecutionContext(tx, grant, reservation.ID, workspaceID, taskID, role, version); err != nil {
			return NativeWorkerReservation{}, err
		}
	}
	if err := recordNativeWorkerEvent(tx, reservation, "NATIVE_WORKER_PROVISION_RESERVED"); err != nil {
		return NativeWorkerReservation{}, err
	}
	if err := tx.Commit(); err != nil {
		return NativeWorkerReservation{}, err
	}
	reservation.Fresh = true
	return reservation, nil
}

// FinishNativeWorker records the actuator's native observation under the same
// current grant that reserved it. An observed new worker is enrolled in this
// transaction. Uncertainty never enrolls a session or permits a retry.
func (s *Store) FinishNativeWorker(grant CoordinatorGrant, reservationID, state, nativeSessionID string) (NativeWorkerReservation, error) {
	return s.finishNativeWorker(grant, reservationID, state, nativeSessionID, nil)
}

func (s *Store) FinishFreshNativeWorker(grant CoordinatorGrant, reservationID, state, nativeSessionID string,
	runtime *core.ProfileRuntime,
) (NativeWorkerReservation, error) {
	if runtime != nil && (!runtime.Valid() || *runtime == (core.ProfileRuntime{}) || nativeSessionID == "") {
		return NativeWorkerReservation{}, errors.New("fresh native runtime observation requires an exact allocated thread and valid readback")
	}
	// Retry the receipt transaction with the already observed result. Native provisioning is outside this retry.
	for attempt := 0; ; attempt++ {
		reservation, err := s.finishNativeWorker(grant, reservationID, state, nativeSessionID, runtime)
		var locked *sqlite.Error
		if attempt == 2 || !errors.As(err, &locked) || locked.Code()&0xff != sqlite3.SQLITE_BUSY {
			return reservation, err
		}
		time.Sleep(time.Duration(attempt+1) * 50 * time.Millisecond)
	}
}

func (s *Store) finishNativeWorker(grant CoordinatorGrant, reservationID, state, nativeSessionID string,
	runtime *core.ProfileRuntime,
) (NativeWorkerReservation, error) {
	if err := validateCoordinatorIdentifier("reservation", reservationID); err != nil {
		return NativeWorkerReservation{}, err
	}
	if state != NativeWorkerObserved && state != NativeWorkerUnknown && state != NativeWorkerFailedDefinite {
		return NativeWorkerReservation{}, errors.New("native provisioning outcome must be OBSERVED, UNKNOWN, or FAILED_DEFINITE")
	}
	if state == NativeWorkerFailedDefinite && nativeSessionID != "" {
		return NativeWorkerReservation{}, errors.New("definite no-attempt failure cannot include a native thread UUID")
	}
	if (state == NativeWorkerObserved || nativeSessionID != "") &&
		(!nativequeue.ValidThreadID(nativeSessionID) || nativeSessionID == "00000000-0000-0000-0000-000000000000") {
		return NativeWorkerReservation{}, errors.New("native provisioning outcome requires a valid runtime thread UUID")
	}
	nativeSessionID = strings.ToLower(nativeSessionID)
	tx, err := s.db.Begin()
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	defer tx.Rollback()
	if err := requireNativeWorkerGrant(tx, grant); err != nil {
		return NativeWorkerReservation{}, err
	}
	reservation, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions
		WHERE id=? AND project_id=? AND mission_id=?`, reservationID, grant.ProjectID, grant.MissionID))
	if errors.Is(err, sql.ErrNoRows) {
		return NativeWorkerReservation{}, errors.New("native provisioning reservation is outside the granted mission")
	}
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	if reservation.GrantVersion != grant.Version || reservation.CoordinatorSessionID != grant.SessionID {
		return NativeWorkerReservation{}, errors.New("native provisioning reservation is bound to a different grant")
	}
	if err := loadNativeWorkerWorkspace(tx, &reservation); err != nil {
		return NativeWorkerReservation{}, err
	}
	if reservation.State != NativeWorkerPending {
		if reservation.State == state && reservation.NativeSessionID == nativeSessionID {
			return reservation, nil
		}
		return NativeWorkerReservation{}, errors.New("native provisioning reservation already has a different outcome")
	}
	if reservation.NativeSessionID != "" && reservation.NativeSessionID != nativeSessionID {
		return NativeWorkerReservation{}, errors.New("native provisioning outcome differs from the recorded thread identity")
	}
	if nativeSessionID != "" {
		var used bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions WHERE lower(id)=?) OR
			EXISTS(SELECT 1 FROM native_worker_provisions WHERE native_session_id=? AND id<>?)`, nativeSessionID, nativeSessionID, reservation.ID).Scan(&used); err != nil {
			return NativeWorkerReservation{}, err
		}
		if used {
			return NativeWorkerReservation{}, errors.New("native thread identity is already recorded")
		}
	}
	reservation.State, reservation.NativeSessionID, reservation.FinishedAt = state, nativeSessionID, time.Now().UTC().Format(time.RFC3339Nano)
	if state == NativeWorkerObserved {
		if _, err := tx.Exec(`INSERT INTO sessions(id,project_id,status,role,created_at) VALUES(?,?,'ENROLLED',?,?)`,
			nativeSessionID, reservation.ProjectID, reservation.Role, reservation.FinishedAt); err != nil {
			return NativeWorkerReservation{}, err
		}
	}
	result, err := tx.Exec(`UPDATE native_worker_provisions SET state=?, native_session_id=NULLIF(?,''), finished_at=?
		WHERE id=? AND state='PENDING'`, state, nativeSessionID, reservation.FinishedAt, reservation.ID)
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 1 {
		return NativeWorkerReservation{}, errors.New("native provisioning reservation changed before finish")
	}
	if runtime != nil {
		updated, err := tx.Exec(`UPDATE fresh_writer_contexts SET observed_runtime=? WHERE reservation_id=?`, Marshal(runtime), reservation.ID)
		if err != nil {
			return NativeWorkerReservation{}, err
		}
		if rows, err := updated.RowsAffected(); err != nil || rows != 1 {
			return NativeWorkerReservation{}, errors.New("native runtime observation has no fresh execution context")
		}
	}
	if err := recordNativeWorkerEvent(tx, reservation, "NATIVE_WORKER_PROVISION_"+state); err != nil {
		return NativeWorkerReservation{}, err
	}
	if state == NativeWorkerFailedDefinite {
		if _, err := tx.Exec(`DELETE FROM writable_worker_fences WHERE reservation_id=?`, reservation.ID); err != nil {
			return NativeWorkerReservation{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return NativeWorkerReservation{}, err
	}
	return reservation, nil
}

func loadNativeWorkerWorkspace(tx *sql.Tx, reservation *NativeWorkerReservation) error {
	if reservation.Role == core.RoleReviewer {
		snapshot, _, err := readSnapshotReviewer(tx, reservation.ID)
		reservation.WorkspaceID = snapshot.Workspace.ID
		return err
	}
	writer, _, err := readWorkspaceWriter(tx, reservation.ID)
	if err != nil {
		return err
	}
	reservation.WorkspaceID = writer.Workspace.ID
	return loadWorkerProvisionAuthority(tx, reservation)
}

func requireNativeWorkerGrant(tx *sql.Tx, grant CoordinatorGrant) error {
	if _, err := requireCoordinatorGrant(tx, grant); err != nil {
		return err
	}
	if grant.NativeSocket == "" {
		return errors.New("coordinator grant does not authorize native worker provisioning")
	}
	return nil
}

// ReconcileNativeWorker records an operator disposition of one unresolved
// provisioning attempt while retaining any known native UUID as evidence.
func (s *Store) ReconcileNativeWorker(projectID, missionID, requestID, reason string) (NativeWorkerReservation, error) {
	for _, field := range []struct{ name, value string }{
		{"project", projectID}, {"mission", missionID}, {"request", requestID}, {"reconciliation reason", reason},
	} {
		if err := validateBoundedIdentifier(field.name, field.value); err != nil {
			return NativeWorkerReservation{}, err
		}
	}
	var result NativeWorkerReservation
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		record, err := readNativeWorker(tx.QueryRow(`SELECT `+nativeWorkerColumns+` FROM native_worker_provisions
			WHERE project_id=? AND mission_id=? AND request_id=?`, projectID, missionID, requestID))
		if err != nil {
			return err
		}
		if record.State == NativeWorkerReconciled {
			result = record
			return nil
		}
		if record.State != NativeWorkerPending && record.State != NativeWorkerUnknown {
			return errors.New("worker provisioning is not unresolved")
		}
		previous := record.State
		record.State, record.FinishedAt = NativeWorkerReconciled, time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec(`UPDATE native_worker_provisions SET state=?,finished_at=? WHERE id=? AND state=?`,
			record.State, record.FinishedAt, record.ID, previous); err != nil {
			return err
		}
		if err := insertMissionEvent(tx, missionID, "NATIVE_WORKER_PROVISION_RECONCILED", map[string]any{
			"project_id": projectID, "request_id": requestID, "reservation_id": record.ID, "previous_state": previous,
			"state": record.State, "reason": reason, "native_session_id": record.NativeSessionID,
		}); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = record
		return nil
	})
	return result, err
}

func readNativeWorker(row interface{ Scan(...any) error }) (NativeWorkerReservation, error) {
	var r NativeWorkerReservation
	var session, finished sql.NullString
	err := row.Scan(&r.ID, &r.ProjectID, &r.MissionID, &r.GrantVersion, &r.CoordinatorSessionID,
		&r.RequestID, &r.Role, &r.State, &session, &r.CreatedAt, &finished)
	if err != nil {
		return NativeWorkerReservation{}, err
	}
	r.NativeSessionID, r.FinishedAt = session.String, finished.String
	return r, nil
}

func recordNativeWorkerEvent(tx *sql.Tx, reservation NativeWorkerReservation, kind string) error {
	return insertMissionEvent(tx, reservation.MissionID, kind, map[string]any{"project_id": reservation.ProjectID,
		"reservation_id": reservation.ID, "request_id": reservation.RequestID, "grant_version": reservation.GrantVersion,
		"coordinator_session_id": reservation.CoordinatorSessionID, "role": reservation.Role,
		"state": reservation.State, "native_session_id": reservation.NativeSessionID})
}
