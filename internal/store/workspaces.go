package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"time"

	"agent-harness/internal/core"
)

// Workspace records the never-assigned Git worktree lifecycle. The provisional
// strategy cannot be used as a native dispatch target.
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
}

const workspaceColumns = "id,project_id,mission_id,COALESCE(workstream_id,''),strategy,repository,directory,base_revision,admin_id,state,version,cleanup_attempts,retry_at,reason,created_at,updated_at"

func scanWorkspace(row interface{ Scan(...any) error }) (Workspace, error) {
	var w Workspace
	err := row.Scan(&w.ID, &w.ProjectID, &w.MissionID, &w.WorkstreamID, &w.Strategy, &w.Repository, &w.Directory,
		&w.BaseRevision, &w.AdminID, &w.State, &w.Version, &w.Attempts, &w.RetryAt, &w.Reason, &w.CreatedAt, &w.UpdatedAt)
	return w, err
}

func (s *Store) ReserveWorktree(project, mission, workstream, repository, workspaceRoot, base, request string) (Workspace, error) {
	if err := validateBoundedIdentifier("workspace request", request); err != nil {
		return Workspace{}, err
	}
	id := core.NewID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	w := Workspace{ID: id, ProjectID: project, MissionID: mission, WorkstreamID: workstream, Strategy: "GIT_WORKTREE",
		Repository: repository, Directory: filepath.Join(workspaceRoot, id), BaseRevision: base,
		State: "RESERVED", Version: 1, CreatedAt: now, UpdatedAt: now}
	_, err := s.db.Exec(`INSERT INTO workspaces(id,project_id,mission_id,workstream_id,strategy,repository,directory,base_revision,request_id,state,version,created_at,updated_at)
		SELECT ?,m.project_id,m.id,NULLIF(?,''),'GIT_WORKTREE',?,?,?,?,'RESERVED',1,?,? FROM missions m
		WHERE m.id=? AND m.project_id=? AND m.status='ACTIVE' ON CONFLICT(project_id,request_id) DO NOTHING`,
		id, workstream, repository, w.Directory, base, request, now, now, mission, project)
	if err != nil {
		return Workspace{}, err
	}
	record, err := scanWorkspace(s.db.QueryRow("SELECT "+workspaceColumns+" FROM workspaces WHERE project_id=? AND request_id=?", project, request))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, errors.New("workspace requires an active mission in the installed project")
	}
	if err != nil {
		return Workspace{}, err
	}
	if record.MissionID != mission || record.WorkstreamID != workstream || record.Repository != repository ||
		filepath.Dir(record.Directory) != workspaceRoot || record.BaseRevision != base {
		return Workspace{}, errors.New("workspace request is already bound to different inputs")
	}
	return record, nil
}

func (s *Store) Workspace(project, id string) (Workspace, error) {
	w, err := scanWorkspace(s.db.QueryRow("SELECT "+workspaceColumns+" FROM workspaces WHERE id=? AND project_id=?", id, project))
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
	return listWorkspaces(s.db, project, "")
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
	return listWorkspaces(tx, grant.ProjectID, grant.MissionID)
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
	w, err := scanWorkspace(tx.QueryRow("SELECT "+workspaceColumns+" FROM workspaces WHERE id=? AND project_id=? AND mission_id=?",
		id, grant.ProjectID, grant.MissionID))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, "", WorkspaceArtifactCapture{}, errors.New("workspace is not recorded in the delegated mission")
	}
	if err != nil {
		return Workspace{}, "", WorkspaceArtifactCapture{}, err
	}
	obligation, err := workspaceCleanupObligation(tx, w)
	var capture WorkspaceArtifactCapture
	if err == nil && obligation == "RETAINED_USED_WRITER_WORKSPACE" {
		capture, err = preservedWorkspaceCleanup(tx, w)
		if errors.Is(err, errPreservedCleanupRequiresEvidence) {
			err = nil
		}
	}
	return w, obligation, capture, err
}

func (s *Store) WorkspaceCleanupObligation(w Workspace) (string, error) {
	return workspaceCleanupObligation(s.db, w)
}

func workspaceCleanupObligation(db interface{ QueryRow(string, ...any) *sql.Row }, w Workspace) (string, error) {
	var disposition string
	err := db.QueryRow(`SELECT CASE
		WHEN EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN writable_worker_retirements r ON r.reservation_id=ww.reservation_id
			WHERE ww.workspace_id=w.id AND r.finished_at IS NOT NULL) THEN 'RETAINED_USED_WRITER_WORKSPACE'
		WHEN EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
			WHERE ww.workspace_id=w.id AND p.state<>'FAILED_DEFINITE') THEN 'NATIVE_WRITER_RETIREMENT_REQUIRED'
		WHEN w.state<>'QUARANTINED' AND EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=w.id)
			THEN 'RETAINED_ARTIFACT_WORKSPACE' ELSE '' END
		FROM workspaces w WHERE w.id=? AND w.project_id=? AND w.version=?`, w.ID, w.ProjectID, w.Version).Scan(&disposition)
	return disposition, err
}

func listWorkspaces(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, project, mission string) ([]Workspace, bool, error) {
	const limit = 32
	rows, err := db.Query("SELECT "+workspaceColumns+` FROM workspaces WHERE project_id=? AND (?='' OR mission_id=?) AND state<>'REMOVED'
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
	return s.transitionWorkspace(w, state, admin, reason, nil)
}

func (s *Store) TransitionPreservedWorkspaceCleanup(w Workspace, state, reason string, capture WorkspaceArtifactCapture) (Workspace, error) {
	if state != "CLEANUP_PENDING" && state != "REMOVED" {
		return Workspace{}, errors.New("unsupported preserved cleanup transition")
	}
	return s.transitionWorkspace(w, state, w.AdminID, reason, &capture)
}

func (s *Store) transitionWorkspace(w Workspace, state, admin, reason string, capture *WorkspaceArtifactCapture) (Workspace, error) {
	allowed := map[string]map[string]bool{
		"RESERVED":        {"PROVISIONING": true, "QUARANTINED": true},
		"PROVISIONING":    {"READY": true, "QUARANTINED": true},
		"READY":           {"CLEANUP_PENDING": true, "QUARANTINED": true},
		"CLEANUP_PENDING": {"REMOVED": true, "QUARANTINED": true, "CLEANUP_RETRY": true, "CLEANUP_PENDING": true},
		"CLEANUP_RETRY":   {"CLEANUP_PENDING": true, "QUARANTINED": true, "REMOVED": true},
	}
	if !allowed[w.State][state] || (state == "READY" && admin == "") || (w.AdminID != "" && admin != w.AdminID) {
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
	result, err := tx.Exec(`UPDATE workspaces SET state=?,version=version+1,admin_id=?,reason=?,updated_at=?,cleanup_attempts=?,retry_at=?
		WHERE id=? AND project_id=? AND version=? AND state=?
		AND (?<>'PROVISIONING' OR EXISTS(SELECT 1 FROM missions m WHERE m.id=workspaces.mission_id AND m.status='ACTIVE'))
		AND (? OR ? NOT IN ('CLEANUP_PENDING','REMOVED') OR (
			NOT EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=workspaces.id)
			AND NOT EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN native_worker_provisions p ON p.id=ww.reservation_id
				WHERE ww.workspace_id=workspaces.id AND p.state<>'FAILED_DEFINITE')))`,
		state, admin, reason, now, attempts, retry, w.ID, w.ProjectID, w.Version, w.State, state, capture != nil, state)
	if err != nil {
		return Workspace{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return Workspace{}, core.ErrStaleVersion
	}
	if _, err := tx.Exec(`INSERT INTO events(id,kind,payload,created_at) VALUES(?,'WORKSPACE_TRANSITION',?,?)`, core.NewID(),
		Marshal(map[string]string{"project_id": w.ProjectID, "workspace_id": w.ID, "from": w.State, "to": state, "reason": reason}), now); err != nil {
		return Workspace{}, err
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, err
	}
	w.State, w.AdminID, w.Reason, w.UpdatedAt, w.Version = state, admin, reason, now, w.Version+1
	w.Attempts, w.RetryAt = attempts, retry
	return w, nil
}
