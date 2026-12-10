package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

var errPreservedCleanupRequiresEvidence = errors.New("used worktree cleanup requires a preserved artifact, independent acceptance and exact managed writer archive")

// WorkspaceArtifactCapture is a custody-attested capture of the pinned bytes
// for an exact handoff. It establishes neither native ownership nor acceptance.
type WorkspaceArtifactCapture struct {
	WorkspaceCandidate
	TaskID       string `json:"task_id"`
	AssignmentID string `json:"assignment_id"`
	Generation   int    `json:"generation"`
	TaskVersion  int    `json:"expected_version"`
	Path         string `json:"path"`
	SHA256       string `json:"sha256"`
}

func (s *Store) CheckNewWorkspaceArtifactCapture(w Workspace, target CommittedArtifactVerificationTarget) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := validateWorkspaceCapture(tx, w, target); err != nil {
		return err
	}
	var occupied bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_candidates WHERE workspace_id=?)
		OR EXISTS(SELECT 1 FROM workspace_artifact_captures WHERE assignment_id=? AND generation=?)`,
		w.ID, target.Assignment.ID, target.Assignment.Generation).Scan(&occupied); err != nil {
		return err
	}
	if occupied {
		return errors.New("workspace or artifact handoff already has a candidate")
	}
	return nil
}

// AcceptedWorkspaceArtifact confirms the original handoff after its assignment
// has been released. It is a read-only replay path for a preserved capture.
func (s *Store) AcceptedWorkspaceArtifact(w Workspace, c WorkspaceArtifactCapture) (bool, error) {
	return acceptedWorkspaceArtifact(s.db, w, c)
}

func acceptedWorkspaceArtifact(db interface {
	QueryRow(string, ...any) *sql.Row
}, w Workspace, c WorkspaceArtifactCapture) (bool, error) {
	var accepted bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM tasks t
		JOIN missions m ON m.id=t.mission_id
		JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation
		JOIN committed_artifact_verifications v ON v.task_id=t.id
		WHERE t.id=? AND m.id=? AND m.project_id=? AND t.state='ACCEPTED' AND t.version=?
		AND a.id=? AND a.generation=? AND a.state='RELEASED' AND v.blob_sha256=?)`,
		c.TaskID, w.MissionID, w.ProjectID, c.TaskVersion+1, c.AssignmentID, c.Generation, c.SHA256).Scan(&accepted)
	return accepted, err
}

func (s *Store) WorkspaceArtifactCapture(w Workspace) (WorkspaceArtifactCapture, bool, error) {
	return readWorkspaceArtifactCapture(s.db, w)
}

func readWorkspaceArtifactCapture(db interface{ QueryRow(string, ...any) *sql.Row }, w Workspace) (WorkspaceArtifactCapture, bool, error) {
	var c WorkspaceArtifactCapture
	err := db.QueryRow(`SELECT c.workspace_id,c.revision,c.git_ref,c.state,a.task_id,a.assignment_id,a.generation,a.task_version,a.path,a.sha256
		FROM workspace_artifact_captures a JOIN workspace_candidates c ON c.workspace_id=a.workspace_id
		JOIN workspaces w ON w.id=c.workspace_id WHERE w.id=? AND w.project_id=?`, w.ID, w.ProjectID).
		Scan(&c.WorkspaceID, &c.Revision, &c.Ref, &c.State, &c.TaskID, &c.AssignmentID, &c.Generation, &c.TaskVersion, &c.Path, &c.SHA256)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceArtifactCapture{}, false, nil
	}
	return c, err == nil, err
}

// PreservedWorkspaceCleanup requires acceptance of the captured artifact and
// an archived worker bound to the same assignment. It does not attest Git or
// filesystem state, which must be checked by the cleanup actuator.
func (s *Store) PreservedWorkspaceCleanup(w Workspace) (WorkspaceArtifactCapture, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	return preservedWorkspaceCleanup(tx, w)
}

func preservedWorkspaceCleanup(tx *sql.Tx, w Workspace) (WorkspaceArtifactCapture, error) {
	c, found, err := readWorkspaceArtifactCapture(tx, w)
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if !found || c.State != "PRESERVED" {
		return WorkspaceArtifactCapture{}, errPreservedCleanupRequiresEvidence
	}
	accepted, err := acceptedWorkspaceArtifact(tx, w, c)
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	var retired bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers ww
		JOIN native_worker_provisions p ON p.id=ww.reservation_id
		JOIN writable_worker_retirements r ON r.reservation_id=p.id
		JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id
		JOIN assignments a ON a.id=ww.assignment_id AND a.session_id=s.id
		WHERE ww.workspace_id=?1 AND ww.task_id=?2 AND ww.assignment_id=?3 AND a.task_id=?2 AND a.generation=?4
		AND p.project_id=?5 AND p.mission_id=?6 AND p.role='implementation' AND p.state='OBSERVED'
		AND r.finished_at IS NOT NULL AND s.status='RETIRED' AND s.role=p.role
		AND NOT EXISTS(SELECT 1 FROM assignments active WHERE active.session_id=s.id AND active.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		AND `+noUnresolvedNativeGoalForRoute+` AND `+noUnresolvedNativeInterruptForRoute+`)`,
		w.ID, c.TaskID, c.AssignmentID, c.Generation, w.ProjectID, w.MissionID).Scan(&retired)
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if !accepted || !retired {
		return WorkspaceArtifactCapture{}, errPreservedCleanupRequiresEvidence
	}
	return c, nil
}

func validateWorkspaceCapture(tx *sql.Tx, w Workspace, target CommittedArtifactVerificationTarget) error {
	if w.ProjectID != target.ProjectID || w.MissionID != target.MissionID {
		return errors.New("workspace and handoff belong to different missions")
	}
	current, err := readCommittedArtifactTarget(tx, target.ProjectID, target.MissionID, target.TaskID)
	if err != nil || current != target {
		return errors.New("artifact capture requires the same current handoff")
	}
	var workspaceState, workspaceStream, taskStream string
	err = tx.QueryRow(`SELECT w.state,COALESCE(w.workstream_id,''),COALESCE(tw.workstream_id,'')
		FROM workspaces w LEFT JOIN task_workstreams tw ON tw.task_id=?
		WHERE w.id=? AND w.project_id=? AND w.mission_id=? AND w.version=?`, target.TaskID, w.ID, w.ProjectID, w.MissionID, w.Version).
		Scan(&workspaceState, &workspaceStream, &taskStream)
	if err != nil || (workspaceState != "READY" && workspaceState != "QUARANTINED") || taskStream != workspaceStream {
		return errors.New("artifact capture requires a retained workspace in the task's workstream")
	}
	var mismatch bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers
		WHERE (workspace_id=? AND COALESCE(assignment_id,'')<>?) OR (assignment_id=? AND workspace_id<>?))`,
		w.ID, target.Assignment.ID, target.Assignment.ID, w.ID).Scan(&mismatch); err != nil {
		return err
	}
	if mismatch {
		return errors.New("artifact capture source differs from the native assignment workspace")
	}
	return nil
}

func (s *Store) ReserveWorkspaceArtifactCapture(w Workspace, target CommittedArtifactVerificationTarget, revision string) (WorkspaceArtifactCapture, error) {
	if !reviewRevisionPattern.MatchString(revision) || revision != strings.ToLower(revision) {
		return WorkspaceArtifactCapture{}, errors.New("artifact capture requires a full Git revision")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	defer tx.Rollback()
	if err := validateWorkspaceCapture(tx, w, target); err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	c := WorkspaceArtifactCapture{
		WorkspaceCandidate: WorkspaceCandidate{WorkspaceID: w.ID, Revision: revision, Ref: "refs/agent-harness/candidates/" + w.ID, State: "PENDING"},
		TaskID:             target.TaskID, AssignmentID: target.Assignment.ID, Generation: target.Assignment.Generation,
		TaskVersion: target.Version, Path: target.Path, SHA256: target.ExpectedSHA256,
	}
	if _, err := tx.Exec(`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at) VALUES(?,?,?,'PENDING',?)`,
		c.WorkspaceID, c.Revision, c.Ref, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	if _, err := tx.Exec(`INSERT INTO workspace_artifact_captures(workspace_id,task_id,assignment_id,generation,task_version,path,sha256)
		VALUES(?,?,?,?,?,?,?)`, c.WorkspaceID, c.TaskID, c.AssignmentID, c.Generation, c.TaskVersion, c.Path, c.SHA256); err != nil {
		return WorkspaceArtifactCapture{}, err
	}
	return c, tx.Commit()
}

func (s *Store) ConfirmWorkspaceArtifactCapture(w Workspace, c WorkspaceArtifactCapture) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	active := CommittedArtifactVerificationTarget{ProjectID: w.ProjectID, MissionID: w.MissionID, TaskID: c.TaskID,
		Version: c.TaskVersion, Path: c.Path, ExpectedSHA256: c.SHA256}
	current, err := readCommittedArtifactTarget(tx, w.ProjectID, w.MissionID, c.TaskID)
	if err == nil {
		active.Assignment = current.Assignment
		if active != current || active.Assignment.ID != c.AssignmentID || active.Assignment.Generation != c.Generation {
			return errors.New("workspace artifact handoff changed before confirmation")
		}
	} else if historical, err := acceptedWorkspaceArtifact(tx, w, c); err != nil || !historical {
		return errors.New("workspace artifact confirmation requires the matching handoff")
	}
	result, err := tx.Exec(`UPDATE workspace_candidates SET state='PRESERVED',verified_at=COALESCE(verified_at,?)
		WHERE workspace_id=? AND revision=? AND git_ref=?
		AND EXISTS(SELECT 1 FROM workspaces WHERE id=? AND project_id=? AND version=? AND state IN ('READY','QUARANTINED'))
		AND EXISTS(SELECT 1 FROM workspace_artifact_captures a WHERE a.workspace_id=workspace_candidates.workspace_id
			AND a.task_id=? AND a.assignment_id=? AND a.generation=? AND a.task_version=? AND a.path=? AND a.sha256=?)`,
		time.Now().UTC().Format(time.RFC3339Nano), w.ID, c.Revision, c.Ref, w.ID, w.ProjectID, w.Version,
		c.TaskID, c.AssignmentID, c.Generation, c.TaskVersion, c.Path, c.SHA256)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("artifact capture reservation changed before confirmation")
	}
	return tx.Commit()
}
