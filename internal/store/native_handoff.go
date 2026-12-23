package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"agent-harness/internal/core"
)

type NativeHandoff struct {
	ProjectID  string
	Assignment core.Assignment
	OutboxID   string
	QueueID    string
	Receipt    string
	Payload    string
	Kind       string
	Outcome    string
	Digest     string
	ReviewText string `json:",omitempty"`
}

// CompleteNativeHandoff binds the worker's receipt to the exact submitted
// directive and stores its checkpoint and claim in one transaction.
func (s *Store) CompleteNativeHandoff(h NativeHandoff) (map[string]string, error) {
	a := h.Assignment
	h.Assignment.State = ""
	if h.Receipt == "" {
		h.Receipt = directiveReceiptDigest(h.ProjectID, a, h.OutboxID, h.QueueID)
	}
	if h.ReviewText != "" {
		if len(h.ReviewText) > maxSharedReviewBytes {
			return nil, errors.New("review artifact exceeds 16 KiB")
		}
		if h.Digest == "" {
			h.Digest = "sha256:" + reviewTextDigest(h.ReviewText)
		}
	}
	for name, value := range map[string]string{"project": h.ProjectID, "task": a.TaskID, "assignment": a.ID, "session": a.SessionID, "outbox": h.OutboxID, "queued message": h.QueueID, "receipt": h.Receipt, "evidence kind": h.Kind} {
		if err := validateBoundedIdentifier(name, value); err != nil {
			return nil, err
		}
	}
	if a.Generation < 1 || strings.TrimSpace(h.Payload) == "" || len(h.Payload) > 8192 {
		return nil, errors.New("handoff requires a positive generation and bounded checkpoint")
	}
	if !strings.HasPrefix(h.Receipt, "sha256:") {
		return nil, errors.New("receipt digest must be a bounded sha256 reference")
	}
	if h.Outcome != "PASS" && h.Outcome != "FAIL" && h.Outcome != "UNKNOWN" {
		return nil, errors.New("invalid handoff evidence outcome")
	}
	if h.ReviewText != "" && (h.Kind != IndependentReviewGate || (h.Outcome != "PASS" && h.Outcome != "FAIL") ||
		!strings.HasPrefix(h.Digest, "sha256:") || validateReviewText(h.ReviewText, strings.TrimPrefix(h.Digest, "sha256:")) != nil) {
		return nil, errors.New("review text requires an independent review PASS or FAIL claim and exact text SHA-256")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	directive, state, err := readDirectiveBinding(tx, h.OutboxID)
	if err != nil {
		return nil, err
	}
	if !directive.matches(h.ProjectID, a) || directive.QueuedMessageID != h.QueueID {
		return nil, errors.New("handoff requires the exact native directive with a recorded queue acknowledgement")
	}
	if h.Digest == "" && h.Kind == CommittedArtifactGate && h.Outcome == "UNKNOWN" {
		var scoped bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM committed_artifact_policies p JOIN fresh_writer_contexts f
			ON f.outbox_id=? AND f.generation=? WHERE p.task_id=? AND p.open_ended_scope IS NOT NULL)`,
			h.OutboxID, a.Generation, a.TaskID).Scan(&scoped); err != nil {
			return nil, err
		}
		if scoped {
			sum := sha256.Sum256([]byte(h.Payload))
			h.Digest = openEndedReportDigestPrefix + hex.EncodeToString(sum[:])
		}
	} else if strings.HasPrefix(h.Digest, openEndedReportDigestPrefix) {
		return nil, errors.New("reserved digest prefix is assigned only by Harness")
	}
	if err := validateBoundedIdentifier("evidence digest", h.Digest); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(Marshal(h)))
	hash := hex.EncodeToString(sum[:])
	// One result can exist for this directive. An identical repeat reads the
	// original result; a changed repeat cannot replace the receipt or report.
	var storedHash, replay string
	if err := tx.QueryRow(`SELECT payload_hash,response FROM native_handoffs WHERE outbox_id=?`, h.OutboxID).Scan(&storedHash, &replay); err == nil {
		if storedHash != hash {
			return nil, errors.New("this directive already has a different combined handoff")
		}
		var authorized bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments a
			JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
			JOIN missions m ON m.id=t.mission_id
			JOIN sessions s ON s.id=a.session_id AND s.project_id=m.project_id AND s.role=t.required_role
			WHERE a.id=? AND a.task_id=? AND a.generation=? AND a.session_id=? AND m.project_id=?
			  AND ((a.state='HANDOFF' AND t.state='VERIFYING') OR (a.state='RELEASED' AND t.state='ACCEPTED'))
			  AND s.status IN ('ENROLLED','PROVISIONAL'))`, a.ID, a.TaskID, a.Generation, a.SessionID, h.ProjectID).Scan(&authorized)
		if err != nil || !authorized {
			return nil, errors.New("combined handoff replay is outside the current assignment binding")
		}
		var result map[string]string
		if json.Unmarshal([]byte(replay), &result) != nil {
			return nil, errors.New("invalid stored handoff response")
		}
		return result, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if state != "SUBMITTED_UNKNOWN" && state != "DELIVERED_UNKNOWN" {
		return nil, errors.New("native directive is not awaiting a combined receipt and handoff")
	}
	if h.Outcome == "PASS" {
		var strategy string
		err := tx.QueryRow(`SELECT w.strategy FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
			WHERE ww.assignment_id=?`, a.ID).Scan(&strategy)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if IsDirectoryWorkspace(strategy) && h.ReviewText == "" {
			return nil, errors.New("directory worker PASS requires submitting its bounded review text for independent verification")
		}
		if strategy == "ARTIFACT_DIRECTORY" && directoryDeliverableReportDigest(h.ReviewText) == "" {
			return nil, errors.New("artifact directory PASS requires one deliverable-sha256 line in the submitted report")
		}
	}
	if h.ReviewText != "" {
		var gate string
		if err := tx.QueryRow(`SELECT required_gate FROM tasks WHERE id=?`, a.TaskID).Scan(&gate); err != nil {
			return nil, err
		}
		if gate != IndependentReviewGate {
			return nil, errors.New("review text is available only for the assigned independent review gate")
		}
	}
	checkpoint, err := checkpointAssignment(tx, &h.ProjectID, a, h.Payload)
	if err != nil {
		return nil, err
	}
	if err := recordDirectiveDelivery(tx, h.ProjectID, a, h.OutboxID, h.QueueID, state, h.Receipt); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	evidence, err := insertEvidence(tx, a, h.Kind, "CLAIM", h.Outcome, h.Digest, "WORKER", now)
	if err != nil {
		return nil, err
	}
	result := map[string]string{"task_id": a.TaskID, "assignment_id": a.ID, "outbox_id": h.OutboxID,
		"queued_message_id": directive.QueuedMessageID, "checkpoint_id": checkpoint, "evidence_id": evidence,
		"assurance": "CLAIM", "delivery_state": "DELIVERED", "state": "VERIFYING"}
	if h.ReviewText != "" {
		result["review_artifact_id"] = evidence
	}
	if _, err := tx.Exec(`INSERT INTO native_handoffs(outbox_id,payload_hash,response,created_at) VALUES(?,?,?,?)`, h.OutboxID, hash, Marshal(result), now); err != nil {
		return nil, err
	}
	if h.ReviewText != "" {
		if _, err := tx.Exec(`INSERT INTO native_review_artifacts(evidence_id,outbox_id,sha256,body) VALUES(?,?,?,?)`,
			evidence, h.OutboxID, strings.TrimPrefix(h.Digest, "sha256:"), h.ReviewText); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
