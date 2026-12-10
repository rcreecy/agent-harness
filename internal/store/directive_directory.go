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
