package store

import (
	"database/sql"
	"errors"
	"time"
)

type WorkspaceCandidate struct {
	WorkspaceID string `json:"workspace_id"`
	Revision    string `json:"revision"`
	Ref         string `json:"git_ref"`
	State       string `json:"state"`
}

// Specialized writers must reserve candidates through their scoped capture gate.
const specializedWorkspaceCapture = `SELECT 1 FROM workspace_native_writers writer
	LEFT JOIN capture_repairs repair ON repair.task_id=writer.task_id
	LEFT JOIN committed_artifact_policies policy ON policy.task_id=writer.task_id
	WHERE (repair.task_id IS NOT NULL OR policy.open_ended_scope IS NOT NULL) AND writer.workspace_id=`

func (s *Store) WorkspaceCandidate(w Workspace) (WorkspaceCandidate, bool, error) {
	var result WorkspaceCandidate
	err := s.db.QueryRow(`SELECT c.workspace_id,c.revision,c.git_ref,c.state FROM workspace_candidates c
		JOIN workspaces w ON w.id=c.workspace_id WHERE w.id=? AND w.project_id=?`, w.ID, w.ProjectID).
		Scan(&result.WorkspaceID, &result.Revision, &result.Ref, &result.State)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceCandidate{}, false, nil
	}
	return result, err == nil, err
}

func (s *Store) ReserveWorkspaceCandidate(w Workspace, revision string) (WorkspaceCandidate, error) {
	if w.State != "READY" && w.State != "QUARANTINED" {
		return WorkspaceCandidate{}, errors.New("workspace candidate requires a retained worktree")
	}
	ref := "refs/agent-harness/candidates/" + w.ID
	_, err := s.db.Exec(`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at)
		SELECT id,?,?,'PENDING',? FROM workspaces WHERE id=? AND project_id=? AND version=? AND state IN ('READY','QUARANTINED')
		AND NOT EXISTS(`+specializedWorkspaceCapture+`workspaces.id)
		ON CONFLICT(workspace_id) DO NOTHING`, revision, ref, time.Now().UTC().Format(time.RFC3339Nano), w.ID, w.ProjectID, w.Version)
	if err != nil {
		return WorkspaceCandidate{}, err
	}
	result, found, err := s.WorkspaceCandidate(w)
	if err != nil {
		return WorkspaceCandidate{}, err
	}
	if !found || result.Ref != ref || result.Revision != revision {
		return WorkspaceCandidate{}, errors.New("workspace candidate is already pinned to a different revision")
	}
	return result, nil
}

func (s *Store) ConfirmWorkspaceCandidate(w Workspace, candidate WorkspaceCandidate) (WorkspaceCandidate, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.Begin()
	if err != nil {
		return WorkspaceCandidate{}, err
	}
	defer tx.Rollback()
	result, err := tx.Exec(`UPDATE workspace_candidates SET state='PRESERVED',verified_at=COALESCE(verified_at,?)
		WHERE workspace_id=? AND revision=? AND git_ref=? AND state IN ('PENDING','PRESERVED')
		AND EXISTS(SELECT 1 FROM workspaces WHERE id=? AND project_id=? AND version=?)
		AND NOT EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=workspace_candidates.workspace_id)
		AND NOT EXISTS(`+specializedWorkspaceCapture+`workspace_candidates.workspace_id)`,
		now, w.ID, candidate.Revision, candidate.Ref, w.ID, w.ProjectID, w.Version)
	if err != nil {
		return WorkspaceCandidate{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return WorkspaceCandidate{}, errors.New("workspace candidate reservation changed before confirmation")
	}
	candidate.State = "PRESERVED"
	return candidate, tx.Commit()
}
