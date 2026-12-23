package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"

	"agent-harness/internal/core"
)

// Workspace records the execution directory and its durable cleanup obligation.
type Workspace struct {
	ID           string `json:"id"`
	ProjectID    string `json:"project_id"`
	MissionID    string `json:"mission_id"`
	WorkstreamID string `json:"workstream_id,omitempty"`
	Strategy     string `json:"strategy"`
	Repository   string `json:"repository"`
	Directory    string `json:"directory"`
	BaseRevision string `json:"base_revision"`
	AdminID      string `json:"admin_id,omitempty"`
	State        string `json:"state"`
	Version      int    `json:"version"`
	Attempts     int    `json:"cleanup_attempts"`
	RetryAt      string `json:"retry_at,omitempty"`
	Reason       string `json:"reason,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	Pinned       bool   `json:"retention_pinned,omitempty"`
}

const legacyWorkspaceColumns = "id,project_id,mission_id,COALESCE(workstream_id,''),strategy,repository,directory,base_revision,admin_id,state,version,cleanup_attempts,retry_at,reason,created_at,updated_at"
const workspaceColumns = legacyWorkspaceColumns + ",EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=workspaces.id)"

// WorkspaceReservationCapacity reports the same project-wide count used by
// delegated preparation, without disclosing workspace identities from other missions.
type WorkspaceReservationCapacity struct {
	Limit             int `json:"limit"`
	Used              int `json:"used"`
	Remaining         int `json:"remaining"`
	CurrentMission    int `json:"current_mission"`
	OtherReservations int `json:"other_reservations"`
}

func readWorkspaceReservationCapacity(tx *sql.Tx, project, mission string) (WorkspaceReservationCapacity, error) {
	capacity := WorkspaceReservationCapacity{Limit: instanceConcurrencyLimit}
	err := tx.QueryRow(`SELECT count(*),COALESCE(sum(CASE WHEN r.mission_id=? AND w.mission_id=r.mission_id AND w.project_id=r.project_id THEN 1 ELSE 0 END),0)
		FROM coordinator_worktree_requests r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.project_id=? AND w.state<>'REMOVED'
		AND NOT (w.state='READY' AND EXISTS (SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
			AND EXISTS (SELECT 1 FROM missions m WHERE m.id=w.mission_id AND m.id=r.mission_id
				AND m.project_id=w.project_id AND m.project_id=r.project_id AND m.status='COMPLETED'))`, mission, project).
		Scan(&capacity.Used, &capacity.CurrentMission)
	if err != nil {
		return WorkspaceReservationCapacity{}, err
	}
	capacity.OtherReservations = capacity.Used - capacity.CurrentMission
	capacity.Remaining = max(0, capacity.Limit-capacity.Used)
	return capacity, nil
}

// CapacityDemand is the coordinator's proposed incremental peak demand before
// releasing existing custody. Count fresh base snapshots among ordinary workspaces.
type CapacityDemand struct {
	OrdinaryWorkspaces int `json:"ordinary_workspaces"`
	RepairWorkspaces   int `json:"repair_workspaces"`
	CaptureSnapshots   int `json:"capture_snapshots"`
	ExecutionSlots     int `json:"execution_slots"`
	Provisions         int `json:"provisions"`
}

type CapacityPlan struct {
	Demand                    CapacityDemand               `json:"demand"`
	Ordinary                  WorkspaceReservationCapacity `json:"ordinary"`
	CaptureSnapshots          NativeWorkerProvisionBudget  `json:"capture_snapshots"`
	ExecutionSlots            NativeWorkerProvisionBudget  `json:"execution_slots"`
	Provisions                NativeWorkerProvisionBudget  `json:"provisions"`
	CompletedRetentionCharges int                          `json:"completed_retention_charges"`
	Shortfalls                []string                     `json:"shortfalls,omitempty"`
	Recommendation            string                       `json:"recommendation,omitempty"`
}

// CoordinatorCapacityPlan forecasts explicitly supplied demand in one read
// transaction. It never reserves a slot or authorizes a historical workspace action.
func (s *Store) CoordinatorCapacityPlan(grant CoordinatorGrant, demand CapacityDemand) (CapacityPlan, error) {
	for _, n := range []int{demand.OrdinaryWorkspaces, demand.RepairWorkspaces, demand.CaptureSnapshots, demand.ExecutionSlots, demand.Provisions} {
		if n < 0 || n > MaxNativeWorkerProvisionAttempts {
			return CapacityPlan{}, errors.New("capacity demand exceeds planning bounds")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CapacityPlan{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return CapacityPlan{}, err
	}
	if !mission.isOpen(false) || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return CapacityPlan{}, errors.New("capacity planning requires an open mission grant")
	}
	plan := CapacityPlan{Demand: demand}
	plan.Ordinary, err = readWorkspaceReservationCapacity(tx, grant.ProjectID, grant.MissionID)
	if err != nil {
		return CapacityPlan{}, err
	}
	plan.CaptureSnapshots.Limit = instanceConcurrencyLimit
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM coordinator_capture_snapshot_requests r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.project_id=? AND w.state<>'REMOVED'`, grant.ProjectID).Scan(&plan.CaptureSnapshots.Used); err != nil {
		return CapacityPlan{}, err
	}
	plan.ExecutionSlots.Used, plan.ExecutionSlots.Limit, err = assignmentCapacity(tx, grant.ProjectID)
	if err != nil {
		return CapacityPlan{}, err
	}
	plan.ExecutionSlots.Limit = min(plan.ExecutionSlots.Limit, grant.MaxConcurrency)
	plan.Provisions, err = readNativeProvisionBudget(tx, grant)
	if err != nil {
		return CapacityPlan{}, err
	}
	for _, capacity := range []*NativeWorkerProvisionBudget{&plan.CaptureSnapshots, &plan.ExecutionSlots, &plan.Provisions} {
		capacity.Remaining = max(0, capacity.Limit-capacity.Used)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM coordinator_worktree_requests r JOIN workspaces w ON w.id=r.workspace_id
		JOIN missions m ON m.id=w.mission_id AND m.id=r.mission_id AND m.project_id=w.project_id AND m.project_id=r.project_id
		WHERE r.project_id=? AND w.state='READY' AND w.cleanup_attempts=0 AND m.status='COMPLETED'
		AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)`, grant.ProjectID).Scan(&plan.CompletedRetentionCharges); err != nil {
		return CapacityPlan{}, err
	}
	if demand.OrdinaryWorkspaces+demand.RepairWorkspaces > plan.Ordinary.Remaining {
		plan.Shortfalls = append(plan.Shortfalls, "ORDINARY_WORKSPACES")
		if plan.CompletedRetentionCharges > 0 {
			plan.Recommendation = "Ask the operator to consider retention pins for eligible completed-mission workspaces under their scoped cleanup grants; otherwise sequence custody release before new preparation."
		}
	}
	if demand.CaptureSnapshots > plan.CaptureSnapshots.Remaining {
		plan.Shortfalls = append(plan.Shortfalls, "CAPTURE_SNAPSHOTS")
	}
	if demand.ExecutionSlots > plan.ExecutionSlots.Remaining {
		plan.Shortfalls = append(plan.Shortfalls, "EXECUTION_SLOTS")
	}
	if demand.Provisions > plan.Provisions.Remaining {
		plan.Shortfalls = append(plan.Shortfalls, "PROVISIONS")
	}
	if err := tx.Commit(); err != nil {
		return CapacityPlan{}, err
	}
	if err := s.validateCoordinatorGrant(ctx, grant); err != nil {
		return CapacityPlan{}, err
	}
	return plan, nil
}

func (s *Store) workspaceReadColumns() string {
	if s.readOnlyBeforeRetention {
		return legacyWorkspaceColumns + ",0"
	}
	return workspaceColumns
}

func scanWorkspace(row interface{ Scan(...any) error }) (Workspace, error) {
	var w Workspace
	err := row.Scan(&w.ID, &w.ProjectID, &w.MissionID, &w.WorkstreamID, &w.Strategy, &w.Repository, &w.Directory,
		&w.BaseRevision, &w.AdminID, &w.State, &w.Version, &w.Attempts, &w.RetryAt, &w.Reason, &w.CreatedAt, &w.UpdatedAt, &w.Pinned)
	return w, err
}

func (s *Store) ReserveWorktree(project, mission, workstream, repository, workspaceRoot, base, request string) (Workspace, error) {
	return s.reserveWorkspace("GIT_WORKTREE", project, mission, workstream, repository, workspaceRoot, base, request)
}

func (s *Store) ReserveRevisionSnapshot(project, mission, workstream, repository, workspaceRoot, base, request string) (Workspace, error) {
	return s.reserveWorkspace("READ_ONLY_SNAPSHOT", project, mission, workstream, repository, workspaceRoot, base, request)
}

func (s *Store) ReserveScratchDirectory(project, mission, workstream, repository, workspaceRoot, request string) (Workspace, error) {
	return s.reserveWorkspace("SCRATCH_DIRECTORY", project, mission, workstream, repository, workspaceRoot, "", request)
}

func (s *Store) reserveWorkspace(strategy, project, mission, workstream, repository, workspaceRoot, base, request string) (Workspace, error) {
	if err := validateBoundedIdentifier("workspace request", request); err != nil {
		return Workspace{}, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback()
	w, _, err := reserveWorkspace(tx, strategy, project, mission, workstream, repository, workspaceRoot, base, request)
	if err != nil {
		return Workspace{}, err
	}
	return w, tx.Commit()
}

// CoordinatorReserveWorkspace is called under the dispatch lock. Its request
// namespace is independent of the operator CLI and survives grant replacement.
func (s *Store) CoordinatorReserveWorkspace(grant CoordinatorGrant, workstream, repository, request, strategy string) (Workspace, error) {
	if err := validateCoordinatorIdentifier("request", request); err != nil {
		return Workspace{}, err
	}
	if grant.WorkspacePrepareRoot == "" || !validWorkspacePreparationGrant(grant) {
		return Workspace{}, errors.New("coordinator grant does not delegate worktree preparation")
	}
	base := grant.WorkspacePrepareBase
	switch {
	case strategy == "GIT_WORKTREE", strategy == "READ_ONLY_SNAPSHOT" && grant.AllowsBaseSnapshot():
	case grant.AllowsDirectoryWorkspace(strategy):
		base = ""
	default:
		return Workspace{}, errors.New("workspace strategy is unavailable under this coordinator grant")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrant(tx, grant)
	if err != nil {
		return Workspace{}, err
	}
	if workstream != "" {
		if err := validateCoordinatorIdentifier("workstream", workstream); err != nil {
			return Workspace{}, err
		}
		var available bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workstreams WHERE id=? AND mission_id=?)`,
			workstream, mission.MissionID).Scan(&available); err != nil {
			return Workspace{}, err
		}
		if !available {
			return Workspace{}, errors.New("workstream is not available in the granted mission")
		}
	}
	w, err := scanWorkspace(tx.QueryRow(`SELECT `+workspaceColumns+` FROM workspaces WHERE id=(
		SELECT workspace_id FROM coordinator_worktree_requests WHERE project_id=? AND mission_id=? AND request_id=?)`,
		mission.ProjectID, mission.MissionID, request))
	if err == nil {
		if w.ProjectID != mission.ProjectID || w.MissionID != mission.MissionID || w.WorkstreamID != workstream || w.Repository != repository ||
			filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot || w.BaseRevision != base || w.Strategy != strategy {
			return Workspace{}, errors.New("workspace request is already bound to different inputs")
		}
		return w, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, err
	}
	capacity, err := readWorkspaceReservationCapacity(tx, mission.ProjectID, mission.MissionID)
	if err != nil {
		return Workspace{}, err
	}
	if capacity.Remaining == 0 {
		return Workspace{}, errors.New("delegated worktree reservation limit reached")
	}
	w, fresh, err := reserveWorkspace(tx, strategy, mission.ProjectID, mission.MissionID, workstream, repository, grant.WorkspacePrepareRoot, base, core.NewID())
	if err != nil {
		return Workspace{}, err
	}
	if !fresh {
		return Workspace{}, errors.New("duplicate workspace reservation identity")
	}
	if _, err := tx.Exec(`INSERT INTO coordinator_worktree_requests(project_id,mission_id,request_id,workspace_id) VALUES(?,?,?,?)`,
		mission.ProjectID, mission.MissionID, request, w.ID); err != nil {
		return Workspace{}, err
	}
	if err := insertMissionEvent(tx, mission.MissionID, "WORKSPACE_RESERVED", map[string]any{
		"project_id": mission.ProjectID, "workspace_id": w.ID, "workstream_id": workstream, "grant_version": grant.Version, "request_id": request,
	}); err != nil {
		return Workspace{}, err
	}
	return w, tx.Commit()
}

func reserveWorkspace(tx *sql.Tx, strategy, project, mission, workstream, repository, workspaceRoot, base, request string) (Workspace, bool, error) {
	id := core.NewID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	w := Workspace{ID: id, ProjectID: project, MissionID: mission, WorkstreamID: workstream, Strategy: strategy,
		Repository: repository, Directory: filepath.Join(workspaceRoot, id), BaseRevision: base,
		State: "RESERVED", Version: 1, CreatedAt: now, UpdatedAt: now}
	result, err := tx.Exec(`INSERT INTO workspaces(id,project_id,mission_id,workstream_id,strategy,repository,directory,base_revision,request_id,state,version,created_at,updated_at)
		SELECT ?,m.project_id,m.id,NULLIF(?,''),?,?,?,?,?,'RESERVED',1,?,? FROM missions m
		WHERE m.id=? AND m.project_id=? AND m.status='ACTIVE' ON CONFLICT(project_id,request_id) DO NOTHING`,
		id, workstream, strategy, repository, w.Directory, base, request, now, now, mission, project)
	if err != nil {
		return Workspace{}, false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Workspace{}, false, err
	}
	if count == 1 {
		return w, true, nil
	}
	record, err := scanWorkspace(tx.QueryRow("SELECT "+workspaceColumns+" FROM workspaces WHERE project_id=? AND request_id=?", project, request))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, errors.New("workspace requires an active mission in the installed project")
	}
	if err != nil {
		return Workspace{}, false, err
	}
	if record.Strategy != strategy || record.MissionID != mission || record.WorkstreamID != workstream || record.Repository != repository ||
		filepath.Dir(record.Directory) != workspaceRoot || record.BaseRevision != base {
		return Workspace{}, false, errors.New("workspace request is already bound to different inputs")
	}
	return record, false, nil
}

func (s *Store) Workspace(project, id string) (Workspace, error) {
	w, err := scanWorkspace(s.db.QueryRow("SELECT "+s.workspaceReadColumns()+" FROM workspaces WHERE id=? AND project_id=?", id, project))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, errors.New("workspace is not recorded in the installed project")
	}
	return w, err
}

func (s *Store) WithWorkspaceLock(id string, fn func() error) error {
	return withDispatchProjectionLock(s.path+"/workspace/"+id, fn)
}

func (s *Store) WithWorkspaceArtifactLock(taskID string, fn func() error) error {
	return withDispatchProjectionLock(s.path+"/workspace-artifact/"+taskID, fn)
}

func (s *Store) Workspaces(project string) ([]Workspace, bool, error) {
	return listWorkspaces(s.db, s.workspaceReadColumns(), project, "")
}

func (s *Store) CoordinatorWorkspaces(grant CoordinatorGrant) ([]Workspace, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	if grant.MissionID == "" {
		return []Workspace{}, false, nil
	}
	return listWorkspaces(tx, s.workspaceReadColumns(), grant.ProjectID, grant.MissionID)
}

type UnfinishedWorkspacePreparation struct {
	RequestID   string `json:"prepare_request_id"`
	WorkspaceID string `json:"workspace_id"`
	Workstream  string `json:"workstream_id,omitempty"`
	Strategy    string `json:"strategy"`
	State       string `json:"state"`
}

// CoordinatorUnfinishedWorkspacePreparations recovers only the arguments of
// earlier coordinator reservations that are still in the current grant's pool.
func (s *Store) CoordinatorUnfinishedWorkspacePreparations(grant CoordinatorGrant) ([]UnfinishedWorkspacePreparation, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return nil, err
	}
	if mission.status != core.MissionActive || grant.WorkspacePrepareRoot == "" || !validWorkspacePreparationGrant(grant) {
		return nil, nil
	}
	rows, err := tx.Query(`SELECT r.request_id,w.id,COALESCE(w.workstream_id,''),w.strategy,w.state,w.directory
		FROM coordinator_worktree_requests r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.project_id=?1 AND r.mission_id=?2 AND w.project_id=r.project_id AND w.mission_id=r.mission_id
		AND w.state IN ('RESERVED','PROVISIONING') AND length(CAST(r.request_id AS BLOB)) BETWEEN 1 AND 256
		AND ((w.strategy='GIT_WORKTREE' AND w.base_revision=?3)
			OR (w.strategy='SCRATCH_DIRECTORY' AND ?4 AND w.base_revision='')
			OR (w.strategy='ARTIFACT_DIRECTORY' AND ?5 AND w.base_revision='')
			OR (w.strategy='READ_ONLY_SNAPSHOT' AND ?6 AND w.base_revision=?3))
		ORDER BY w.created_at,w.id LIMIT ?7`, grant.ProjectID, grant.MissionID, grant.WorkspacePrepareBase,
		grant.AllowScratchWorkspace, grant.AllowArtifactWorkspace, grant.AllowsBaseSnapshot(), instanceConcurrencyLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []UnfinishedWorkspacePreparation
	for rows.Next() {
		var item UnfinishedWorkspacePreparation
		var directory string
		if err := rows.Scan(&item.RequestID, &item.WorkspaceID, &item.Workstream, &item.Strategy, &item.State, &directory); err != nil {
			return nil, err
		}
		if directory != filepath.Join(grant.WorkspacePrepareRoot, item.WorkspaceID) ||
			validateCoordinatorIdentifier("request", item.RequestID) != nil {
			continue
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) CoordinatorOldestWorkspace(grant CoordinatorGrant) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return "", err
	}
	var id string
	err = tx.QueryRow(`SELECT id FROM workspaces WHERE project_id=? AND mission_id=? AND state<>'REMOVED' ORDER BY rtrim(created_at,'Z'),id LIMIT 1`,
		grant.ProjectID, grant.MissionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// CoordinatorWorkspaceCleanup reads the workspace and its durable cleanup
// obligations in the same authorized snapshot.
func (s *Store) CoordinatorWorkspaceCleanup(grant CoordinatorGrant, id string) (Workspace, string, WorkspaceArtifactCapture, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, "", WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return Workspace{}, "", WorkspaceArtifactCapture{}, err
	}
	w, err := readScopedWorkspace(tx, s.workspaceReadColumns(), grant, id)
	if err != nil {
		return Workspace{}, "", WorkspaceArtifactCapture{}, err
	}
	obligation, err := workspaceCleanupObligation(tx, w, s.readOnlyBeforeSnapshotReviewers)
	var capture WorkspaceArtifactCapture
	if err == nil && obligation == "RETAINED_USED_WRITER_WORKSPACE" {
		capture, err = preservedWorkspaceCleanup(tx, w)
		if errors.Is(err, errPreservedCleanupRequiresEvidence) {
			err = nil
		}
	}
	return w, obligation, capture, err
}

func readScopedWorkspace(tx *sql.Tx, columns string, grant CoordinatorGrant, id string) (Workspace, error) {
	w, err := scanWorkspace(tx.QueryRow(`SELECT `+columns+` FROM workspaces WHERE id=? AND project_id=? AND mission_id=?`,
		id, grant.ProjectID, grant.MissionID))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, errors.New("workspace is not recorded in the delegated mission")
	}
	return w, err
}

func (s *Store) WorkspaceCleanupObligation(w Workspace) (string, error) {
	return workspaceCleanupObligation(s.db, w, s.readOnlyBeforeSnapshotReviewers)
}

// CoordinatorSetWorkspaceRetention pins or releases an exact workspace before
// destructive cleanup starts. The same workspace lock serializes removal.
func (s *Store) CoordinatorSetWorkspaceRetention(grant CoordinatorGrant, id string, version int, pinned bool) (Workspace, error) {
	if !grant.AllowWorkspaceCleanup || version < 1 {
		return Workspace{}, errors.New("workspace retention requires a cleanup grant and current workspace version")
	}
	if err := validateCoordinatorIdentifier("workspace", id); err != nil {
		return Workspace{}, err
	}
	var result Workspace
	err := s.WithWorkspaceLock(id, func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
			return err
		}
		w, err := readScopedWorkspace(tx, workspaceColumns, grant, id)
		if err != nil {
			return err
		}
		if w.Version != version {
			return core.ErrStaleVersion
		}
		if w.Attempts != 0 {
			return errors.New("workspace retention cannot change after destructive cleanup starts")
		}
		switch w.State {
		case "RESERVED", "PROVISIONING", "READY", "QUARANTINED":
		default:
			return errors.New("workspace retention cannot change after destructive cleanup starts")
		}
		if w.Pinned == pinned {
			result = w
			return nil
		}
		if pinned {
			_, err = tx.Exec(`INSERT INTO workspace_retention_pins(workspace_id) VALUES(?)`, id)
		} else {
			_, err = tx.Exec(`DELETE FROM workspace_retention_pins WHERE workspace_id=?`, id)
		}
		if err != nil {
			return err
		}
		w.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if _, err := tx.Exec(`UPDATE workspaces SET version=version+1,updated_at=? WHERE id=? AND version=?`, w.UpdatedAt, id, w.Version); err != nil {
			return err
		}
		w.Pinned, w.Version = pinned, w.Version+1
		if err := insertMissionEvent(tx, w.MissionID, "WORKSPACE_RETENTION_CHANGED", map[string]any{
			"project_id": w.ProjectID, "workspace_id": id, "version": w.Version, "retention_pinned": pinned, "grant_version": grant.Version,
		}); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = w
		return nil
	})
	return result, err
}

// CoordinatorUnusedWorktreeCleanup authorizes only a worktree prepared through
// the delegated pool. Even a failed writer reservation is excluded from this
// path so native history must be resolved by the normal recovery procedures.
func (s *Store) CoordinatorUnusedWorktreeCleanup(grant CoordinatorGrant, w Workspace) error {
	if !grant.AllowUnusedWorktreeCleanup || !validUnusedWorktreeCleanupGrant(grant) ||
		w.ProjectID != grant.ProjectID || w.MissionID != grant.MissionID ||
		filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot || w.BaseRevision != grant.WorkspacePrepareBase {
		return errors.New("unused workspace cleanup requires the matching delegated pool and revision")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return err
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM coordinator_worktree_requests r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.project_id=? AND r.mission_id=? AND w.project_id=r.project_id AND w.mission_id=r.mission_id AND w.id=? AND w.version=?
	AND w.strategy='GIT_WORKTREE' AND NOT EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_candidates c WHERE c.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=w.id))`,
		w.ProjectID, w.MissionID, w.ID, w.Version).Scan(&eligible); err != nil {
		return err
	}
	if !eligible {
		return errors.New("unused workspace cleanup requires a delegated worktree without writer or candidate history")
	}
	return nil
}

func (s *Store) CoordinatorScratchCleanup(grant CoordinatorGrant, w Workspace) error {
	if !grant.AllowWorkspaceCleanup || !grant.AllowsDirectoryWorkspace(w.Strategy) || !validScratchWorkspaceGrant(grant) ||
		w.BaseRevision != "" || w.ProjectID != grant.ProjectID || w.MissionID != grant.MissionID ||
		filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot {
		return errors.New("scratch cleanup requires explicit cleanup and current pool delegation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return err
	}
	var eligible bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM coordinator_worktree_requests r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.project_id=? AND r.mission_id=? AND w.project_id=r.project_id AND w.mission_id=r.mission_id AND w.id=? AND w.version=?
		AND w.strategy IN ('SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY') AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers rr WHERE rr.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_candidates c WHERE c.workspace_id=w.id)
		AND (NOT EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.workspace_id=w.id) OR `+acceptedScratchRetirement+`))`,
		w.ProjectID, w.MissionID, w.ID, w.Version).Scan(&eligible); err != nil {
		return err
	}
	if !eligible {
		return errors.New("scratch cleanup requires a delegated reservation and independently preserved handoff for used workspace")
	}
	return verifyRetainedScratchReport(tx, w)
}

const acceptedScratchRows = `FROM workspace_native_writers sw
	JOIN native_worker_provisions p ON p.id=sw.reservation_id AND p.project_id=w.project_id AND p.mission_id=w.mission_id
	JOIN writable_worker_retirements retired ON retired.reservation_id=p.id AND retired.finished_at IS NOT NULL AND retired.repair_outbox_id IS NULL
	JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role='implementation' AND s.status='RETIRED'
	JOIN assignments a ON a.id=sw.assignment_id AND a.session_id=s.id AND a.task_id=sw.task_id AND a.state='RELEASED'
	JOIN tasks t ON t.id=a.task_id AND t.mission_id=w.mission_id AND t.generation=a.generation AND t.state='ACCEPTED'
	JOIN events accepted ON accepted.kind='TASK_ACCEPTED' AND accepted.task_id=t.id AND accepted.assignment_id=a.id AND accepted.generation=a.generation
	JOIN evidence e ON e.id=CASE WHEN json_valid(accepted.payload) THEN json_extract(accepted.payload,'$.evidence_id') END
		AND e.task_id=t.id AND e.assignment_id=a.id AND e.generation=a.generation
	JOIN native_review_artifacts ar ON ar.evidence_id=e.id AND e.digest='sha256:'||ar.sha256
	JOIN events review ON review.kind='REVIEW_ATTESTED' AND review.task_id=t.id AND review.assignment_id=a.id AND review.generation=a.generation
		AND review.created_at=accepted.created_at AND CASE WHEN json_valid(review.payload) THEN
			json_extract(review.payload,'$.submitted_artifact')=1 AND json_extract(review.payload,'$.evidence_id')=e.id
			AND json_extract(review.payload,'$.artifact_id')=e.id AND json_extract(review.payload,'$.artifact_sha256')=ar.sha256
			AND json_extract(review.payload,'$.assurance')='OPERATOR_ATTESTED'
			AND json_extract(review.payload,'$.project_id')=w.project_id AND json_extract(review.payload,'$.mission_id')=w.mission_id END
	WHERE sw.workspace_id=w.id AND p.state='OBSERVED'
	AND NOT EXISTS(SELECT 1 FROM assignments other WHERE other.session_id=s.id AND other.id<>a.id)
	AND ` + noUnresolvedNativeInterruptForRoute + ` AND ` + noUnresolvedNativeGoalForRoute

const acceptedScratchRetirement = `EXISTS(SELECT 1 ` + acceptedScratchRows + `)`

func verifyRetainedScratchReport(tx *sql.Tx, w Workspace) error {
	var task, evidence string
	err := tx.QueryRow(`SELECT (SELECT t.id `+acceptedScratchRows+`),(SELECT e.id `+acceptedScratchRows+`)
		FROM workspaces w WHERE w.id=? AND w.project_id=? AND w.version=?
		AND EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
			WHERE ww.workspace_id=w.id AND p.state<>'FAILED_DEFINITE')`, w.ID, w.ProjectID, w.Version).Scan(&task, &evidence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.New("scratch cleanup could not identify its preserved report")
	}
	report, err := readNativeReviewArtifact(tx, w.ProjectID, w.MissionID, task, evidence)
	if err != nil || w.Strategy != "ARTIFACT_DIRECTORY" {
		return err
	}
	retained, err := readDirectoryDeliverable(tx, w.ID)
	if err != nil || retained.EvidenceID != evidence || !reportPinsDirectoryDeliverable(report.Text, retained.SHA256) {
		return errors.New("artifact directory cleanup requires the exact accepted report and preserved file")
	}
	return nil
}

func workspaceCleanupObligation(db interface{ QueryRow(string, ...any) *sql.Row }, w Workspace, beforeSnapshotReviewers bool) (string, error) {
	var disposition string
	archiveRequired := "0"
	if w.Strategy == "READ_ONLY_SNAPSHOT" && !beforeSnapshotReviewers {
		archiveRequired = snapshotCleanupObligation
	}
	preservedScratch := "0"
	if IsDirectoryWorkspace(w.Strategy) {
		preservedScratch = acceptedScratchRetirement
	}
	err := db.QueryRow(`SELECT CASE
		WHEN ? THEN 'RETENTION_PINNED'
		WHEN `+archiveRequired+` THEN 'NATIVE_REVIEWER_ARCHIVE_REQUIRED'
		WHEN `+preservedScratch+` THEN ''
		WHEN EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN writable_worker_retirements r ON r.reservation_id=ww.reservation_id
			WHERE ww.workspace_id=w.id AND r.finished_at IS NOT NULL) THEN 'RETAINED_USED_WRITER_WORKSPACE'
		WHEN EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
			WHERE ww.workspace_id=w.id AND p.state<>'FAILED_DEFINITE') THEN 'NATIVE_WRITER_RETIREMENT_REQUIRED'
		WHEN w.state<>'QUARANTINED' AND EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=w.id)
			THEN 'RETAINED_ARTIFACT_WORKSPACE' ELSE '' END
		FROM workspaces w WHERE w.id=? AND w.project_id=? AND w.version=?`, w.Pinned, w.ID, w.ProjectID, w.Version).Scan(&disposition)
	return disposition, err
}

func listWorkspaces(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, columns, project, mission string) ([]Workspace, bool, error) {
	const limit = 32
	rows, err := db.Query("SELECT "+columns+` FROM workspaces WHERE project_id=? AND (?='' OR mission_id=?) AND state<>'REMOVED'
		ORDER BY CASE state WHEN 'QUARANTINED' THEN 0 WHEN 'CLEANUP_RETRY' THEN 1 WHEN 'CLEANUP_PENDING' THEN 2 ELSE 3 END,
		created_at,id LIMIT ?`, project, mission, mission, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]Workspace, 0, limit)
	for rows.Next() {
		if len(items) == limit {
			return items, true, nil
		}
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, false, err
		}
		items = append(items, w)
	}
	return items, false, rows.Err()
}

func (s *Store) TransitionWorkspace(w Workspace, state, admin, reason string) (Workspace, error) {
	return s.transitionWorkspace(w, state, admin, reason, nil, "")
}

func (s *Store) RecordRevisionSnapshotDirectory(w Workspace, identity string) (Workspace, error) {
	return s.RecordWorkspaceDirectory(w, identity)
}

func (s *Store) RecordWorkspaceDirectory(w Workspace, identity string) (Workspace, error) {
	if (w.Strategy != "READ_ONLY_SNAPSHOT" && !IsDirectoryWorkspace(w.Strategy)) || w.State != "PROVISIONING" || w.AdminID != "" ||
		validateBoundedIdentifier("directory identity", identity) != nil {
		return Workspace{}, errors.New("directory identity requires an unbound provisioning reservation")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.Exec(`UPDATE workspaces SET admin_id=?,version=version+1,updated_at=?
		WHERE id=? AND project_id=? AND version=? AND strategy=? AND state='PROVISIONING' AND admin_id=''`,
		identity, now, w.ID, w.ProjectID, w.Version, w.Strategy)
	if err != nil {
		return Workspace{}, err
	}
	if rows, err := result.RowsAffected(); err != nil || rows != 1 {
		return Workspace{}, core.ErrStaleVersion
	}
	w.AdminID, w.UpdatedAt, w.Version = identity, now, w.Version+1
	return w, nil
}

func (s *Store) TransitionPreservedWorkspaceCleanup(w Workspace, state, reason string, capture WorkspaceArtifactCapture) (Workspace, error) {
	if state != "CLEANUP_PENDING" && state != "REMOVED" {
		return Workspace{}, errors.New("unsupported preserved cleanup transition")
	}
	return s.transitionWorkspace(w, state, w.AdminID, reason, &capture, "")
}

// ArchivedUnhandedWorkspaceCleanup identifies the specific protected archive
// that permits inspection of an unchanged worktree for operator-only removal.
func (s *Store) ArchivedUnhandedWorkspaceCleanup(w Workspace, outbox string) error {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return archivedUnhandedWorkspaceCleanup(tx, w, outbox)
}

func archivedUnhandedWorkspaceCleanup(tx *sql.Tx, w Workspace, outbox string) error {
	if w.Strategy != "GIT_WORKTREE" || w.Pinned || validateBoundedIdentifier("repair directive", outbox) != nil {
		return errors.New("unhanded cleanup requires an unpinned Git worktree and exact directive")
	}
	if pending, _, err := readRestoreCustody(tx); err != nil || pending {
		return errors.New("unhanded cleanup requires resolved restore custody")
	}
	var turn string
	if err := tx.QueryRow(`SELECT r.repair_turn_id FROM writable_worker_retirements r
		JOIN workspace_native_writers ww ON ww.reservation_id=r.reservation_id
		JOIN assignments a ON a.id=ww.assignment_id JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		WHERE ww.workspace_id=? AND r.repair_outbox_id=? AND r.finished_at IS NOT NULL
		AND (SELECT value FROM runtime_state WHERE key='dispatch_mode')='PAUSED'`, w.ID, outbox).Scan(&turn); err != nil {
		return errors.New("unhanded cleanup requires the exact completed archive and paused dispatch before replacement")
	}
	target, err := readManagedWriterRepair(tx, w.ProjectID, outbox, turn, true)
	if err != nil || !target.Archived || target.Workspace != w {
		return errors.New("unhanded cleanup archive or workspace identity changed")
	}
	return nil
}

func (s *Store) TransitionArchivedUnhandedWorkspaceCleanup(w Workspace, state, reason, outbox string) (Workspace, error) {
	if validateBoundedIdentifier("repair directive", outbox) != nil || (state != "CLEANUP_PENDING" && state != "REMOVED" && state != "CLEANUP_RETRY" && state != "QUARANTINED") {
		return Workspace{}, errors.New("unsupported unhanded cleanup transition")
	}
	return s.transitionWorkspace(w, state, w.AdminID, reason, nil, outbox)
}

func (s *Store) transitionWorkspace(w Workspace, state, admin, reason string, capture *WorkspaceArtifactCapture, unhandedOutbox string) (Workspace, error) {
	allowed := map[string]map[string]bool{
		"RESERVED":        {"PROVISIONING": true, "QUARANTINED": true},
		"PROVISIONING":    {"READY": true, "QUARANTINED": true},
		"READY":           {"CLEANUP_PENDING": true, "QUARANTINED": true},
		"CLEANUP_PENDING": {"REMOVED": true, "QUARANTINED": true, "CLEANUP_RETRY": true, "CLEANUP_PENDING": true},
		"CLEANUP_RETRY":   {"CLEANUP_PENDING": true, "QUARANTINED": true, "REMOVED": true},
	}
	settleAbsentDirectory := (w.Strategy == "READ_ONLY_SNAPSHOT" || IsDirectoryWorkspace(w.Strategy)) && state == "REMOVED" &&
		(w.State == "RESERVED" || w.State == "QUARANTINED") && admin == w.AdminID
	if (!allowed[w.State][state] && !settleAbsentDirectory) || (state == "READY" && admin == "") || (w.AdminID != "" && admin != w.AdminID) {
		return Workspace{}, errors.New("invalid workspace transition")
	}
	clock := time.Now().UTC()
	now := clock.Format(time.RFC3339Nano)
	attempts, retry := w.Attempts, ""
	if state == "CLEANUP_PENDING" {
		attempts++
		retry = clock.Add(time.Duration(attempts) * 15 * time.Second).Format(time.RFC3339Nano)
	} else if state == "CLEANUP_RETRY" {
		retry = w.RetryAt
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback()
	if capture != nil {
		current, err := preservedWorkspaceCleanup(tx, w)
		if err != nil || current != *capture {
			return Workspace{}, errors.New("preserved worktree cleanup proof changed")
		}
	}
	if unhandedOutbox != "" {
		if err := archivedUnhandedWorkspaceCleanup(tx, w, unhandedOutbox); err != nil {
			return Workspace{}, err
		}
	}
	if IsDirectoryWorkspace(w.Strategy) && (state == "CLEANUP_PENDING" || state == "REMOVED") {
		if err := verifyRetainedScratchReport(tx, w); err != nil {
			return Workspace{}, err
		}
	}
	result, err := tx.Exec(`UPDATE workspaces SET state=?,version=version+1,admin_id=?,reason=?,updated_at=?,cleanup_attempts=?,retry_at=?
		WHERE id=? AND project_id=? AND version=? AND state=? AND strategy=?
		AND (?<>'PROVISIONING' OR EXISTS(SELECT 1 FROM missions m WHERE m.id=workspaces.mission_id AND m.status='ACTIVE'))
		AND (strategy NOT IN ('READ_ONLY_SNAPSHOT','SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY') OR ? NOT IN ('CLEANUP_PENDING','REMOVED') OR NOT EXISTS(
			SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=workspaces.id))
		AND (strategy<>'READ_ONLY_SNAPSHOT' OR ? NOT IN ('CLEANUP_PENDING','REMOVED')
			OR NOT EXISTS(SELECT 1 FROM workspaces w WHERE w.id=workspaces.id AND `+snapshotCleanupObligation+`))
		AND (strategy NOT IN ('SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY') OR ? NOT IN ('CLEANUP_PENDING','REMOVED') OR NOT EXISTS(
			SELECT 1 FROM workspace_native_reviewers rr WHERE rr.workspace_id=workspaces.id))
		AND (? OR ? NOT IN ('CLEANUP_PENDING','REMOVED') OR (
			NOT EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=workspaces.id)
			AND (NOT EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
				WHERE ww.workspace_id=workspaces.id AND p.state<>'FAILED_DEFINITE')
				OR (strategy IN ('SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY') AND EXISTS(SELECT 1 FROM workspaces w WHERE w.id=workspaces.id AND `+acceptedScratchRetirement+`)))))`,
		state, admin, reason, now, attempts, retry, w.ID, w.ProjectID, w.Version, w.State, w.Strategy, state, state, state, state, capture != nil || unhandedOutbox != "", state)
	if err != nil {
		return Workspace{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return Workspace{}, core.ErrStaleVersion
	}
	event := map[string]any{"project_id": w.ProjectID, "workspace_id": w.ID, "from": w.State, "to": state, "reason": reason,
		"version": w.Version + 1, "cleanup_attempts": attempts, "retry_at": retry}
	if unhandedOutbox != "" {
		event["archived_unhanded_outbox"] = unhandedOutbox
	}
	if _, err := tx.Exec(`INSERT INTO events(id,kind,payload,created_at) VALUES(?,'WORKSPACE_TRANSITION',?,?)`, core.NewID(), Marshal(event), now); err != nil {
		return Workspace{}, err
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, err
	}
	w.State, w.AdminID, w.Reason, w.UpdatedAt, w.Version = state, admin, reason, now, w.Version+1
	w.Attempts, w.RetryAt = attempts, retry
	return w, nil
}
