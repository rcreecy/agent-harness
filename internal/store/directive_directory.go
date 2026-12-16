package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"

	"agent-harness/internal/core"
)

func readSharedDirectoryReference(tx *sql.Tx, task string, acceptance taskAcceptance) (*DirectiveDirectoryDeliverable, error) {
	var ref DirectiveDirectoryDeliverable
	err := tx.QueryRow(`WITH decision AS (
		SELECT a.assignment_id,a.task_id,CASE WHEN length(CAST(r.payload AS BLOB))<=8192 AND json_valid(r.payload) THEN r.payload END AS proof
		FROM events a JOIN events r ON r.kind='REVIEW_ATTESTED' AND r.assignment_id=a.assignment_id AND r.task_id=a.task_id
			AND r.generation=a.generation AND r.created_at=a.created_at
		WHERE a.id=? AND a.task_id=? AND a.kind='TASK_ACCEPTED')
		SELECT w.id,d.sha256 FROM decision
		JOIN workspace_native_writers ww ON ww.assignment_id=decision.assignment_id AND ww.task_id=decision.task_id
		JOIN workspaces w ON w.id=ww.workspace_id AND w.strategy='ARTIFACT_DIRECTORY'
		JOIN workspace_directory_deliverables d ON d.workspace_id=w.id
		WHERE d.evidence_id=? AND json_extract(proof,'$.evidence_id')=d.evidence_id
		AND json_extract(proof,'$.artifact_id')=d.evidence_id AND json_extract(proof,'$.submitted_artifact')=1
		AND json_extract(proof,'$.assurance')='OPERATOR_ATTESTED' AND json_extract(proof,'$.revision')=?
		AND json_extract(proof,'$.project_id')=w.project_id AND json_extract(proof,'$.mission_id')=w.mission_id
		AND json_extract(proof,'$.shared_deliverable_workspace_id')=w.id
		AND json_extract(proof,'$.shared_deliverable_sha256')=d.sha256
		AND length(CAST(w.id AS BLOB)) BETWEEN 1 AND 256
		AND typeof(d.sha256)='text' AND length(CAST(d.sha256 AS BLOB))=64`,
		acceptance.EventID, task, acceptance.EvidenceID, acceptance.Revision).Scan(&ref.ID, &ref.SHA256)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !reviewDigestPattern.MatchString(ref.SHA256)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ref, nil
}

type SharedDirectoryDeliverable struct {
	TaskID string `json:"prerequisite_task_id"`
	ID     string `json:"deliverable_id"`
	SHA256 string `json:"sha256"`
	Base64 string `json:"base64"`
}

type DirectoryDeliverableMeasurement struct {
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
}

// MeasureWorkerDirectoryDeliverable reads an advisory digest for the writer's own fixed file.
// The handoff and separate capture still establish the exact preserved bytes.
func (s *Store) MeasureWorkerDirectoryDeliverable(project string, a core.Assignment, outbox string,
	measure func(Workspace) (DirectoryDeliverableMeasurement, error),
) (DirectoryDeliverableMeasurement, error) {
	if measure == nil || validateBoundedIdentifier("outbox", outbox) != nil {
		return DirectoryDeliverableMeasurement{}, errors.New("deliverable measurement requires an installed reader and exact outbox")
	}
	w, err := s.liveDirectiveArtifactDirectory(project, a, outbox)
	if err != nil {
		return DirectoryDeliverableMeasurement{}, err
	}
	result, err := measure(w)
	if err != nil {
		return DirectoryDeliverableMeasurement{}, err
	}
	current, err := s.liveDirectiveArtifactDirectory(project, a, outbox)
	if err != nil || current != w {
		return DirectoryDeliverableMeasurement{}, errors.New("the deliverable assignment or workspace changed during measurement")
	}
	return result, nil
}

func (s *Store) liveDirectiveArtifactDirectory(project string, a core.Assignment, outbox string) (Workspace, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Workspace{}, err
	}
	defer tx.Rollback()
	if _, err := assignmentTaskState(tx, project, a); err != nil {
		return Workspace{}, err
	}
	directive, state, err := readDirectiveBinding(tx, outbox)
	if err != nil || !directive.matches(project, a) || directive.ReceiptKind != "native_turn" ||
		(state != "SUBMITTED_UNKNOWN" && state != "DELIVERED_UNKNOWN" && state != "DELIVERED") ||
		validateBoundedIdentifier("queued message", directive.QueuedMessageID) != nil {
		return Workspace{}, errors.New("deliverable measurement requires the exact acknowledged fresh writer directive")
	}
	w, err := scanWorkspace(tx.QueryRow(`SELECT `+workspaceColumns+` FROM workspaces
		WHERE project_id=? AND strategy='ARTIFACT_DIRECTORY' AND state='READY' AND admin_id<>'' AND id=(
			SELECT ww.workspace_id FROM workspace_native_writers ww
			JOIN native_worker_provisions p ON p.id=ww.reservation_id
			JOIN fresh_writer_contexts f ON f.reservation_id=p.id
			JOIN assignments a ON a.id=ww.assignment_id JOIN tasks t ON t.id=a.task_id
			WHERE a.id=? AND a.state IN ('CLAIMED','ACTIVE') AND t.mission_id=workspaces.mission_id
			AND ww.task_id=t.id AND p.project_id=workspaces.project_id AND p.mission_id=t.mission_id
			AND p.role='implementation' AND p.state='OBSERVED' AND p.native_session_id=a.session_id
			AND f.generation=a.generation AND f.outbox_id=? AND f.started_turn_id=?)`, project, a.ID, outbox, directive.QueuedMessageID))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, errors.New("deliverable measurement requires this writer's current artifact directory")
	}
	return w, err
}

// The assignment, direct dependency, approval and bytes are observed in the
// same snapshot. The workspace directory may already have been removed.
func (s *Store) ReadSharedDirectoryDeliverable(project string, a core.Assignment, outbox, id string) (SharedDirectoryDeliverable, error) {
	if validateBoundedIdentifier("outbox", outbox) != nil || validateBoundedIdentifier("deliverable", id) != nil {
		return SharedDirectoryDeliverable{}, errors.New("deliverable read requires an exact outbox and deliverable ID")
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SharedDirectoryDeliverable{}, err
	}
	defer tx.Rollback()
	if _, err := assignmentTaskState(tx, project, a); err != nil {
		return SharedDirectoryDeliverable{}, err
	}
	directive, state, err := readDirectiveBinding(tx, outbox)
	if err != nil || !directive.matches(project, a) ||
		(state != "SUBMITTED_UNKNOWN" && state != "DELIVERED_UNKNOWN" && state != "DELIVERED") ||
		validateBoundedIdentifier("queued message", directive.QueuedMessageID) != nil {
		return SharedDirectoryDeliverable{}, errors.New("deliverable read requires the exact live directive with a queue acknowledgement")
	}
	var source, mission string
	var generation int
	err = tx.QueryRow(`SELECT p.id,p.mission_id,p.generation FROM workspaces w
		JOIN workspace_native_writers ww ON ww.workspace_id=w.id
		JOIN tasks p ON p.id=ww.task_id AND p.mission_id=w.mission_id
		JOIN task_dependencies d ON d.prerequisite_id=p.id
		JOIN tasks t ON t.id=d.task_id AND t.mission_id=p.mission_id
		WHERE w.id=? AND w.project_id=? AND w.strategy='ARTIFACT_DIRECTORY' AND t.id=?
		AND p.state='ACCEPTED' AND p.required_gate='INDEPENDENT_REVIEW'`, id, project, a.TaskID).Scan(&source, &mission, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return SharedDirectoryDeliverable{}, errors.New("deliverable is not shared with this exact dependent assignment")
	}
	if err != nil {
		return SharedDirectoryDeliverable{}, err
	}
	acceptance, err := readTaskAcceptance(tx, source, generation, IndependentReviewGate)
	if err != nil {
		return SharedDirectoryDeliverable{}, err
	}
	if acceptance.Status != "RECORDED" {
		return SharedDirectoryDeliverable{}, errors.New("prerequisite acceptance is unconfirmed")
	}
	ref, err := readSharedDirectoryReference(tx, source, acceptance)
	if err != nil {
		return SharedDirectoryDeliverable{}, err
	}
	if ref == nil || ref.ID != id {
		return SharedDirectoryDeliverable{}, errors.New("deliverable is not shared with this exact dependent assignment")
	}
	file, err := readDirectoryDeliverable(tx, id)
	if err != nil {
		return SharedDirectoryDeliverable{}, err
	}
	report, err := readNativeReviewArtifact(tx, project, mission, source, acceptance.EvidenceID)
	if err != nil || file.SHA256 != ref.SHA256 || file.EvidenceID != acceptance.EvidenceID || !reportPinsDirectoryDeliverable(report.Text, file.SHA256) {
		return SharedDirectoryDeliverable{}, errors.New("preserved deliverable differs from the authorized sharing decision")
	}
	return SharedDirectoryDeliverable{TaskID: source, ID: id, SHA256: file.SHA256, Base64: base64.StdEncoding.EncodeToString(file.Body)}, nil
}
