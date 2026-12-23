package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

const DirectoryDeliverableName = "deliverable"
const MaxDirectoryDeliverableBytes = 16 << 10

type DirectoryDeliverable struct {
	WorkspaceID string `json:"workspace_id"`
	EvidenceID  string `json:"evidence_id"`
	SHA256      string `json:"sha256"`
	Size        int    `json:"size"`
	Body        []byte `json:"-"`
}

type DirectoryCaptureWriter struct {
	SessionID     string
	TurnID        string
	reservationID string
	taskID        string
	evidenceID    string
}

func (s *Store) PreserveDirectoryDeliverable(grant CoordinatorGrant, w Workspace, digest string, body []byte, expected DirectoryCaptureWriter) (DirectoryDeliverable, error) {
	if w.Strategy != "ARTIFACT_DIRECTORY" || !grant.AllowArtifactWorkspace || !reviewDigestPattern.MatchString(digest) ||
		!validDirectoryDeliverable(digest, body) {
		return DirectoryDeliverable{}, errors.New("artifact directory capture requires the exact bounded deliverable and SHA-256")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return DirectoryDeliverable{}, err
	}
	current, err := readScopedWorkspace(tx, workspaceColumns, grant, w.ID)
	if err != nil || current != w || w.State != "READY" || !directoryWorkspaceInGrant(grant, w) {
		return DirectoryDeliverable{}, errors.New("artifact capture requires the current delegated directory")
	}
	writer, err := readDirectoryCaptureWriter(tx, grant, w.ID)
	if err != nil || writer != expected {
		return DirectoryDeliverable{}, errors.New("artifact capture requires the exact observed native handoff")
	}
	task, evidence := writer.taskID, writer.evidenceID
	report, err := readNativeReviewArtifact(tx, w.ProjectID, w.MissionID, task, evidence)
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	if !reportPinsDirectoryDeliverable(report.Text, digest) {
		return DirectoryDeliverable{}, errors.New("preserved file must match the exact digest pinned by the submitted report")
	}
	write, err := tx.Exec(`INSERT INTO workspace_directory_deliverables(workspace_id,evidence_id,sha256,body,recorded_at)
		VALUES(?,?,?,?,?) ON CONFLICT(workspace_id) DO NOTHING`, w.ID, evidence, digest, body, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	observed, err := readDirectoryDeliverable(tx, w.ID)
	if err != nil || observed.SHA256 != digest || observed.EvidenceID != evidence {
		return DirectoryDeliverable{}, errors.New("artifact directory already has a different or invalid preserved deliverable")
	}
	if writer.TurnID != "" {
		// Preserve the file and settle its exact native execution together.
		updated, err := tx.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=?
			WHERE reservation_id=? AND started_turn_id=? AND (settled_turn_id IS NULL OR settled_turn_id=?)`,
			writer.TurnID, writer.reservationID, writer.TurnID, writer.TurnID)
		if err != nil {
			return DirectoryDeliverable{}, err
		}
		if n, err := updated.RowsAffected(); err != nil || n != 1 {
			return DirectoryDeliverable{}, errors.New("fresh directory writer turn changed before preservation")
		}
	}
	count, err := write.RowsAffected()
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	if count == 1 {
		payload := map[string]any{
			"project_id": w.ProjectID, "workspace_id": w.ID, "task_id": task, "evidence_id": evidence, "sha256": digest,
			"grant_version": grant.Version, "coordinator_session_id": grant.SessionID,
		}
		if writer.TurnID != "" {
			payload["worker_reservation_id"] = writer.reservationID
			payload["native_terminal_turn_id"] = writer.TurnID
		}
		if err := insertMissionEvent(tx, w.MissionID, "DIRECTORY_DELIVERABLE_PRESERVED", payload); err != nil {
			return DirectoryDeliverable{}, err
		}
	}
	return observed, tx.Commit()
}

const directoryHandoffRows = `FROM workspaces w
	JOIN coordinator_worktree_requests cr ON cr.workspace_id=w.id AND cr.project_id=w.project_id AND cr.mission_id=w.mission_id
	JOIN workspace_native_writers ww ON ww.workspace_id=w.id
	JOIN native_worker_provisions p ON p.id=ww.reservation_id AND p.project_id=w.project_id AND p.mission_id=w.mission_id
	JOIN workspace_writer_runtime_routes route ON route.reservation_id=p.id
	JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id AND s.role='implementation' AND s.status='ENROLLED'
	JOIN assignments a ON a.id=ww.assignment_id AND a.session_id=s.id AND a.task_id=ww.task_id AND a.state='HANDOFF'
	JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation AND t.mission_id=w.mission_id AND t.state='VERIFYING'
	JOIN evidence e ON e.assignment_id=a.id AND e.task_id=t.id AND e.generation=a.generation
	JOIN native_review_artifacts r ON r.evidence_id=e.id
	JOIN native_handoffs h ON h.outbox_id=r.outbox_id
	LEFT JOIN fresh_writer_contexts f ON f.reservation_id=p.id
	JOIN directives receipt ON receipt.id=h.outbox_id
	JOIN directive_bindings d ON d.id=h.outbox_id AND d.project_id=w.project_id AND d.mission_id=w.mission_id
		AND d.task_id=t.id AND d.assignment_id=a.id AND d.generation=a.generation AND d.state='DELIVERED'
	WHERE w.id=? AND route.socket_path=? AND route.profile_path=? AND p.state='OBSERVED'
	AND (f.reservation_id IS NULL OR (f.generation=a.generation AND f.outbox_id=d.id AND f.started_turn_id IS NOT NULL
		AND json_extract(receipt.payload,'$.receipt_kind')='native_turn'
		AND json_extract(receipt.payload,'$.queued_message_id')=f.started_turn_id
		AND (f.settled_turn_id IS NULL OR f.settled_turn_id=f.started_turn_id)))
	AND e.kind=t.required_gate AND e.assurance='CLAIM' AND e.source='WORKER' AND e.outcome='PASS'
	AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements retirement WHERE retirement.reservation_id=p.id)
	AND NOT EXISTS(SELECT 1 FROM assignments other WHERE other.session_id=s.id AND other.id<>a.id AND other.state IN ('CLAIMED','ACTIVE','HANDOFF'))
	AND NOT EXISTS(SELECT 1 FROM directive_bindings other WHERE other.assignment_id=a.id AND other.id<>d.id)
	AND ` + noUnresolvedNativeInterruptForRoute + ` AND ` + noUnresolvedNativeGoalForRoute

func (s *Store) DirectoryDeliverableWriter(grant CoordinatorGrant, workspace string) (DirectoryCaptureWriter, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return DirectoryCaptureWriter{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return DirectoryCaptureWriter{}, err
	}
	w, err := readScopedWorkspace(tx, workspaceColumns, grant, workspace)
	if err != nil || w.Strategy != "ARTIFACT_DIRECTORY" || !directoryWorkspaceInGrant(grant, w) {
		return DirectoryCaptureWriter{}, errors.New("artifact capture requires the current delegated directory")
	}
	return readDirectoryCaptureWriter(tx, grant, workspace)
}

func readDirectoryCaptureWriter(tx *sql.Tx, grant CoordinatorGrant, workspace string) (DirectoryCaptureWriter, error) {
	var worker DirectoryCaptureWriter
	err := tx.QueryRow(nativeDirectiveBindings+` SELECT s.id,COALESCE(f.started_turn_id,''),p.id,t.id,e.id `+directoryHandoffRows,
		workspace, grant.NativeSocket, grant.WritableCodexProfile).
		Scan(&worker.SessionID, &worker.TurnID, &worker.reservationID, &worker.taskID, &worker.evidenceID)
	return worker, err
}

func reportPinsDirectoryDeliverable(report, digest string) bool {
	return digest != "" && directoryDeliverableReportDigest(report) == digest
}

func directoryDeliverableReportDigest(report string) string {
	const prefix = "deliverable-sha256: "
	var pinned string
	for _, line := range strings.Split(report, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, prefix) {
			if pinned != "" || !reviewDigestPattern.MatchString(strings.TrimPrefix(line, prefix)) {
				return ""
			}
			pinned = strings.TrimPrefix(line, prefix)
		}
	}
	return pinned
}

func directoryWorkspaceInGrant(grant CoordinatorGrant, w Workspace) bool {
	return grant.AllowsDirectoryWorkspace(w.Strategy) && filepath.Dir(w.Directory) == grant.WorkspacePrepareRoot
}

func (s *Store) DirectoryDeliverable(w Workspace) (DirectoryDeliverable, error) {
	return readDirectoryDeliverable(s.db, w.ID)
}

func (s *Store) CoordinatorDirectoryDeliverable(grant CoordinatorGrant, id string) (DirectoryDeliverable, error) {
	if !grant.AllowArtifactWorkspace {
		return DirectoryDeliverable{}, errors.New("deliverable read requires an artifact workspace grant")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return DirectoryDeliverable{}, err
	}
	w, err := readScopedWorkspace(tx, workspaceColumns, grant, id)
	if err != nil || w.Strategy != "ARTIFACT_DIRECTORY" || !directoryWorkspaceInGrant(grant, w) {
		return DirectoryDeliverable{}, errors.New("deliverable read requires the exact artifact directory")
	}
	retained, err := readDirectoryDeliverable(tx, id)
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	var task string
	if err := tx.QueryRow(`SELECT t.id FROM evidence e JOIN tasks t ON t.id=e.task_id AND t.generation=e.generation
		JOIN workspace_native_writers ww ON ww.assignment_id=e.assignment_id AND ww.task_id=t.id
		WHERE e.id=? AND t.mission_id=? AND ww.workspace_id=?`, retained.EvidenceID, w.MissionID, w.ID).Scan(&task); err != nil {
		return DirectoryDeliverable{}, errors.New("preserved file has no matching current report")
	}
	report, err := readNativeReviewArtifact(tx, w.ProjectID, w.MissionID, task, retained.EvidenceID)
	if err != nil || !reportPinsDirectoryDeliverable(report.Text, retained.SHA256) {
		return DirectoryDeliverable{}, errors.New("preserved file differs from its submitted report")
	}
	return retained, nil
}

func readDirectoryDeliverable(db interface{ QueryRow(string, ...any) *sql.Row }, workspace string) (DirectoryDeliverable, error) {
	result := DirectoryDeliverable{WorkspaceID: workspace}
	err := db.QueryRow(`SELECT evidence_id,sha256,CASE WHEN typeof(body)='blob' AND length(body) BETWEEN 1 AND ? THEN body END
		FROM workspace_directory_deliverables WHERE workspace_id=?`, MaxDirectoryDeliverableBytes, workspace).
		Scan(&result.EvidenceID, &result.SHA256, &result.Body)
	if err != nil {
		return DirectoryDeliverable{}, err
	}
	if !validDirectoryDeliverable(result.SHA256, result.Body) {
		return DirectoryDeliverable{}, errors.New("preserved directory deliverable failed digest verification")
	}
	result.Size = len(result.Body)
	return result, nil
}

func validDirectoryDeliverable(digest string, body []byte) bool {
	if len(body) == 0 || len(body) > MaxDirectoryDeliverableBytes {
		return false
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]) == digest
}

func verifyDirectoryDeliverables(db *sql.DB) error {
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='workspace_directory_deliverables' AND type='table')`).Scan(&exists); err != nil || !exists {
		return err
	}
	rows, err := db.Query(`SELECT w.strategy,d.sha256,CASE WHEN typeof(d.body)='blob' AND length(d.body) BETWEEN 1 AND ? THEN d.body END,ar.body
		FROM workspace_directory_deliverables d LEFT JOIN workspaces w ON w.id=d.workspace_id
		LEFT JOIN native_review_artifacts ar ON ar.evidence_id=d.evidence_id`, MaxDirectoryDeliverableBytes)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var digest string
		var strategy, report sql.NullString
		var body []byte
		if err := rows.Scan(&strategy, &digest, &body, &report); err != nil {
			return err
		}
		if strategy.String != "ARTIFACT_DIRECTORY" || !validDirectoryDeliverable(digest, body) || !reportPinsDirectoryDeliverable(report.String, digest) {
			return errors.New("preserved directory deliverable failed backup integrity verification")
		}
	}
	return rows.Err()
}
