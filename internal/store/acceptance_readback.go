package store

import (
	"database/sql"
	"errors"
)

type taskAcceptance struct {
	Status            string `json:"status"`
	EventID           string `json:"event_id,omitempty"`
	EvidenceID        string `json:"evidence_id,omitempty"`
	Assurance         string `json:"decision_assurance,omitempty"`
	Source            string `json:"evidence_source,omitempty"`
	EvidenceAssurance string `json:"evidence_assurance,omitempty"`
	Revision          string `json:"revision,omitempty"`
	AcceptedAt        string `json:"accepted_at,omitempty"`
}

// A task's state and the evidence selected by its acceptance transaction are
// read separately. Older generic acceptance events omitted the evidence ID.
func readTaskAcceptance(tx *sql.Tx, taskID string, generation int, gate string) (taskAcceptance, error) {
	report := taskAcceptance{Status: "EVIDENCE_UNATTRIBUTED"}
	var legacy bool
	var eventEvidence, artifactEvidence, artifactRevision, reviewEvidence, reviewRevision sql.NullString
	err := tx.QueryRow(`SELECT CASE WHEN length(CAST(a.id AS BLOB))<=256 THEN a.id ELSE '' END,
		CASE WHEN length(CAST(a.created_at AS BLOB))<=40 THEN a.created_at ELSE '' END,
		COALESCE(a.payload='{"state":"ACCEPTED"}',0), CASE WHEN length(CAST(a.payload AS BLOB))<=1024 AND json_valid(a.payload)
		THEN CASE WHEN json_extract(a.payload,'$.state')='ACCEPTED' AND json_type(a.payload,'$.evidence_id')='text'
		THEN json_extract(a.payload,'$.evidence_id') END END,
		CASE WHEN length(CAST(v.evidence_id AS BLOB))<=256 THEN v.evidence_id END,
		CASE WHEN length(CAST(v.revision AS BLOB))<=64 THEN v.revision END,
		CASE WHEN length(CAST(r.payload AS BLOB))<=8192 AND json_valid(r.payload) THEN json_extract(r.payload,'$.evidence_id') END,
		CASE WHEN length(CAST(r.payload AS BLOB))<=8192 AND json_valid(r.payload) THEN json_extract(r.payload,'$.revision') END
		FROM events a JOIN assignments x ON x.id=a.assignment_id AND x.task_id=a.task_id AND x.generation=a.generation
		LEFT JOIN committed_artifact_verifications v ON v.task_id=a.task_id AND ?3='COMMITTED_ARTIFACT'
		LEFT JOIN events r ON r.kind='REVIEW_ATTESTED' AND r.task_id=a.task_id AND r.assignment_id=a.assignment_id
			AND r.generation=a.generation AND r.created_at=a.created_at AND ?3='INDEPENDENT_REVIEW'
		WHERE a.task_id=?1 AND a.generation=?2 AND a.kind='TASK_ACCEPTED' AND x.state='RELEASED'
		ORDER BY rtrim(a.created_at,'Z') DESC,a.id DESC,rtrim(r.created_at,'Z') DESC,r.id DESC LIMIT 1`, taskID, generation, gate).
		Scan(&report.EventID, &report.AcceptedAt, &legacy, &eventEvidence, &artifactEvidence, &artifactRevision, &reviewEvidence, &reviewRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return report, nil
	}
	if err != nil {
		return taskAcceptance{}, err
	}
	evidence := eventEvidence.String
	var revision string
	switch gate {
	case CommittedArtifactGate:
		evidence, revision = artifactEvidence.String, artifactRevision.String
	case IndependentReviewGate:
		evidence, revision = reviewEvidence.String, reviewRevision.String
	}
	protected := gate == CommittedArtifactGate || gate == IndependentReviewGate
	if validateCoordinatorIdentifier("evidence", evidence) != nil || (!eventEvidence.Valid && !legacy) ||
		(eventEvidence.Valid && evidence != eventEvidence.String) ||
		(protected && !reviewRevisionPattern.MatchString(revision)) {
		return report, nil
	}
	var assurance, source string
	err = tx.QueryRow(`SELECT e.assurance,e.source FROM evidence e JOIN events a ON a.assignment_id=e.assignment_id
		AND a.task_id=e.task_id AND a.generation=e.generation
		WHERE e.id=? AND e.task_id=? AND e.generation=? AND e.kind=? AND e.outcome='PASS' AND a.id=?
		AND e.assurance IN ('OBSERVED','CLAIM') AND e.source IN ('LOCAL','WORKER','LEGACY')`,
		evidence, taskID, generation, gate, report.EventID).Scan(&assurance, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return report, nil
	}
	if err != nil {
		return taskAcceptance{}, err
	}
	decisionAssurance := assurance
	if gate == IndependentReviewGate {
		decisionAssurance = OperatorAttestedAssurance
	} else if assurance != "OBSERVED" {
		return report, nil
	}
	if gate == CommittedArtifactGate && (assurance != "OBSERVED" || source != "LOCAL") {
		return report, nil
	}
	report.Status, report.EvidenceID, report.Assurance, report.Source, report.Revision = "RECORDED", evidence, decisionAssurance, source, revision
	if decisionAssurance != assurance {
		report.EvidenceAssurance = assurance
	}
	return report, nil
}
