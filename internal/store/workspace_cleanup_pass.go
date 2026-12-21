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

// CoordinatorPendingWorkspaceCleanup selects recorded attempts for startup
// confirmation. A selected item still requires current custody checks.
func (s *Store) CoordinatorPendingWorkspaceCleanup(grant CoordinatorGrant) ([]WorkspaceCleanupCandidate, bool, error) {
	const maximum = 4
	if !grant.AllowWorkspaceCleanup || grant.ArtifactGitExecutable == "" {
		return nil, false, errors.New("pending cleanup requires cleanup delegation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(`SELECT w.id,w.version FROM workspaces w WHERE w.project_id=? AND w.mission_id=?
		AND w.state IN ('CLEANUP_PENDING','CLEANUP_RETRY') AND w.cleanup_attempts>0
		AND (w.strategy='GIT_WORKTREE' OR (w.strategy='READ_ONLY_SNAPSHOT' AND ?) OR
			(w.strategy='SCRATCH_DIRECTORY' AND ?) OR (w.strategy='ARTIFACT_DIRECTORY' AND ?))
		AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
		ORDER BY w.updated_at,w.id LIMIT ?`, grant.ProjectID, grant.MissionID, grant.AllowSnapshotCleanup,
		grant.AllowScratchWorkspace, grant.AllowArtifactWorkspace, maximum+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]WorkspaceCleanupCandidate, 0, maximum)
	for rows.Next() {
		if len(items) == maximum {
			return items, true, nil
		}
		var item WorkspaceCleanupCandidate
		if err := rows.Scan(&item.ID, &item.Version); err != nil {
			return nil, false, err
		}
		items = append(items, item)
	}
	return items, false, rows.Err()
}

type UnsettledWorkspaceCleanupPass struct {
	RequestID string `json:"request_id"`
	Limit     int    `json:"limit"`
	After     string `json:"after_workspace_id,omitempty"`
}

// CoordinatorUnsettledWorkspaceCleanupPasses exposes replay inputs for the
// current grant. Each effect still goes through the exact cleanup operation.
func (s *Store) CoordinatorUnsettledWorkspaceCleanupPasses(grant CoordinatorGrant) ([]UnsettledWorkspaceCleanupPass, bool, error) {
	const maximum = 8
	if !grant.AllowWorkspaceCleanup || grant.ArtifactGitExecutable == "" {
		return nil, false, errors.New("cleanup pass inventory requires cleanup delegation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(`SELECT p.request_id,p.item_limit,p.after_workspace_id,p.items,p.truncated FROM workspace_cleanup_passes p
		WHERE p.project_id=? AND p.mission_id=? AND p.coordinator_session_id=? AND p.grant_version=?
		AND length(CAST(p.request_id AS BLOB))<=256 AND length(CAST(p.after_workspace_id AS BLOB))<=256
		AND EXISTS(SELECT 1 FROM json_each(CASE WHEN length(CAST(p.items AS BLOB))<=4096 AND json_valid(p.items) THEN p.items ELSE '[]' END) item
			JOIN workspaces w ON w.id=json_extract(CASE WHEN item.type='object' THEN item.value ELSE '{}' END,'$.workspace_id')
				AND w.project_id=p.project_id AND w.mission_id=p.mission_id
			WHERE NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
			AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY')
			AND json_type(CASE WHEN item.type='object' THEN item.value ELSE '{}' END,'$.expected_version')='integer'
			AND CASE WHEN w.state='READY' THEN w.version=CAST(item.value->>'expected_version' AS INTEGER)
				ELSE w.version>=CAST(item.value->>'expected_version' AS INTEGER) END)
		ORDER BY p.request_id`, grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var requests []UnsettledWorkspaceCleanupPass
	for rows.Next() {
		var request UnsettledWorkspaceCleanupPass
		var raw string
		var more bool
		if err := rows.Scan(&request.RequestID, &request.Limit, &request.After, &raw, &more); err != nil {
			return nil, false, err
		}
		if _, err := readWorkspaceCleanupPass(request.RequestID, request.After, request.Limit, raw, more); err != nil {
			continue
		}
		if len(requests) == maximum {
			return requests, true, nil
		}
		requests = append(requests, request)
	}
	return requests, false, rows.Err()
}

func readWorkspaceCleanupPass(request, after string, limit int, raw string, more bool) ([]WorkspaceCleanupCandidate, error) {
	var items []WorkspaceCleanupCandidate
	if limit < 1 || limit > 4 || validateBoundedIdentifier("cleanup request", request) != nil ||
		(after != "" && validateBoundedIdentifier("workspace cursor", after) != nil) ||
		len(raw) > 4096 || json.Unmarshal([]byte(raw), &items) != nil || items == nil ||
		len(items) > limit || (more && len(items) != limit) {
		return nil, errors.New("recorded cleanup request has invalid inputs")
	}
	last := after
	for _, item := range items {
		if validateBoundedIdentifier("workspace", item.ID) != nil || item.ID <= last || item.Version < 1 {
			return nil, errors.New("recorded cleanup request has invalid targets")
		}
		last = item.ID
	}
	return items, nil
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
	err = tx.QueryRow(`SELECT item_limit,after_workspace_id,CASE WHEN length(CAST(items AS BLOB))<=4096 THEN items ELSE '' END,
		truncated,coordinator_session_id,grant_version FROM workspace_cleanup_passes
		WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, request).
		Scan(&priorLimit, &priorAfter, &raw, &more, &ownerSession, &ownerVersion)
	if err == nil {
		if ownerSession != grant.SessionID || ownerVersion != grant.Version {
			return nil, false, errors.New("cleanup request belongs to a prior grant")
		}
		if priorLimit != limit || priorAfter != after {
			return nil, false, errors.New("recorded cleanup request has different inputs")
		}
		items, err := readWorkspaceCleanupPass(request, after, limit, raw, more)
		return items, more && err == nil, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	rows, err := tx.Query(nativeDirectiveBindings+` SELECT id,version FROM (SELECT w.id,w.version FROM workspaces w
		JOIN workspace_artifact_captures c ON c.workspace_id=w.id
		JOIN workspace_candidates candidate ON candidate.workspace_id=w.id AND candidate.state='PRESERVED'
		JOIN workspace_native_writers ww ON ww.workspace_id=w.id AND ww.assignment_id=c.assignment_id AND ww.task_id=c.task_id
		JOIN writable_worker_retirements r ON r.reservation_id=ww.reservation_id AND r.finished_at IS NOT NULL
		JOIN tasks t ON t.id=c.task_id AND t.mission_id=w.mission_id AND t.version=c.task_version+1
		JOIN assignments a ON a.id=c.assignment_id AND a.task_id=t.id AND a.generation=c.generation AND a.state='RELEASED'
		WHERE w.project_id=?1 AND w.mission_id=?2 AND w.strategy='GIT_WORKTREE' AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY') AND w.id>?3
		AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=w.id)
		AND (t.state='ACCEPTED' OR `+supersededCaptureWriterProof+`)
		UNION SELECT w.id,w.version FROM workspaces w `+snapshotCleanupProofRows+`
		AND w.project_id=?1 AND w.mission_id=?2 AND w.strategy='READ_ONLY_SNAPSHOT'
		AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY') AND w.id>?3 AND ?5
		UNION SELECT w.id,w.version FROM workspaces w `+supersededSnapshotCleanupProofRows+`
		AND w.project_id=?1 AND w.mission_id=?2 AND w.strategy='READ_ONLY_SNAPSHOT'
		AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY') AND w.id>?3 AND ?5
		UNION SELECT w.id,w.version FROM workspaces w `+baseSnapshotCleanupProofRows+`
		AND w.project_id=?1 AND w.mission_id=?2 AND w.strategy='READ_ONLY_SNAPSHOT'
		AND w.state IN ('READY','CLEANUP_PENDING','CLEANUP_RETRY') AND w.id>?3 AND ?5 AND ?9
		AND w.directory=?8||w.id AND w.base_revision=?10 AND r.socket_path=?11 AND r.profile_path=?12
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
		grant.AllowScratchWorkspace, grant.AllowArtifactWorkspace, grant.WorkspacePrepareRoot+string(filepath.Separator),
		grant.AllowsBaseSnapshot(), grant.WorkspacePrepareBase, grant.NativeSocket, grant.SnapshotReviewerProfile)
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
