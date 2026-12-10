package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
)

type WorkspaceCleanupCandidate struct {
	ID      string `json:"workspace_id"`
	Version int    `json:"expected_version"`
}

// ReservePreservedCleanupPass pins a bounded shortlist before any removal.
// Replaying the request can only revisit its original workspaces and versions.
func (s *Store) ReservePreservedCleanupPass(grant CoordinatorGrant, request string, limit int, after string) ([]WorkspaceCleanupCandidate, bool, error) {
	if !grant.AllowWorkspaceCleanup || grant.ArtifactGitExecutable == "" || limit < 1 || limit > 4 {
		return nil, false, errors.New("preserved cleanup pass requires scope and a bounded limit")
	}
	if err := validateBoundedIdentifier("cleanup request", request); err != nil {
		return nil, false, err
	}
	if after != "" {
		if err := validateBoundedIdentifier("workspace cursor", after); err != nil {
			return nil, false, err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	var priorLimit, ownerVersion int
	var priorAfter, raw, ownerSession string
	var more bool
	err = tx.QueryRow(`SELECT item_limit,after_workspace_id,items,truncated,coordinator_session_id,grant_version FROM workspace_cleanup_passes
		WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, request).
		Scan(&priorLimit, &priorAfter, &raw, &more, &ownerSession, &ownerVersion)
	if err == nil {
		if ownerSession != grant.SessionID || ownerVersion != grant.Version {
			return nil, false, errors.New("cleanup request belongs to a prior grant")
		}
		var items []WorkspaceCleanupCandidate
		if priorLimit != limit || priorAfter != after || len(raw) > 4096 || json.Unmarshal([]byte(raw), &items) != nil ||
			items == nil || len(items) > limit || (more && len(items) != limit) {
			return nil, false, errors.New("recorded cleanup request has different or invalid inputs")
		}
		return items, more, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	rows, err := tx.Query(nativeDirectiveBindings+` SELECT id,version FROM (SELECT w.id,w.version FROM workspaces w
		JOIN workspace_artifact_captures c ON c.workspace_id=w.id
		JOIN workspace_candidates candidate ON candidate.workspace_id=w.id AND candidate.state='PRESERVED'
		JOIN workspace_native_writers ww ON ww.workspace_id=w.id AND ww.assignment_id=c.assignment_id AND ww.task_id=c.task_id
		JOIN writable_worker_retirements r ON r.reservation_id=ww.reservation_id AND r.finished_at IS NOT NULL
		JOIN tasks t ON t.id=c.task_id AND t.mission_id=w.mission_id AND t.state='ACCEPTED' AND t.version=c.task_version+1
		WHERE w.project_id=?1 AND w.mission_id=?2 AND w.strategy='GIT_WORKTREE' AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY') AND w.id>?3
		AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
		UNION SELECT w.id,w.version FROM workspaces w `+snapshotCleanupProofRows+`
		AND w.project_id=?1 AND w.mission_id=?2 AND w.strategy='READ_ONLY_SNAPSHOT'
		AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY') AND w.id>?3 AND ?5
		UNION SELECT w.id,w.version FROM workspaces w
		JOIN coordinator_worktree_requests r ON r.workspace_id=w.id AND r.project_id=w.project_id AND r.mission_id=w.mission_id
		WHERE w.project_id=?1 AND w.mission_id=?2 AND w.id>?3 AND w.directory=?8||w.id
		AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY')
		AND ((?6 AND w.strategy='SCRATCH_DIRECTORY') OR (?7 AND w.strategy='ARTIFACT_DIRECTORY'))
		AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers reviewer WHERE reviewer.workspace_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_candidates candidate WHERE candidate.workspace_id=w.id)
		AND EXISTS(SELECT 1 `+acceptedScratchRows+`
			AND (w.strategy='SCRATCH_DIRECTORY' OR EXISTS(SELECT 1 FROM workspace_directory_deliverables file
				WHERE file.workspace_id=w.id AND file.evidence_id=e.id))))
		ORDER BY id LIMIT ?4`, grant.ProjectID, grant.MissionID, after, limit+1, grant.AllowSnapshotCleanup,
		grant.AllowScratchWorkspace, grant.AllowArtifactWorkspace, grant.WorkspacePrepareRoot+string(filepath.Separator))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]WorkspaceCleanupCandidate, 0, limit)
	for rows.Next() {
		if len(items) == limit {
			more = true
			break
		}
		var item WorkspaceCleanupCandidate
		if err := rows.Scan(&item.ID, &item.Version); err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec(`INSERT INTO workspace_cleanup_passes(project_id,mission_id,coordinator_session_id,grant_version,request_id,item_limit,after_workspace_id,items,truncated)
		VALUES(?,?,?,?,?,?,?,?,?)`, grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, request, limit, after, Marshal(items), more); err != nil {
		return nil, false, err
	}
	return items, more, tx.Commit()
}
