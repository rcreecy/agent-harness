package store

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

const reviewCapacityPrefix = "review-capacity-"

func ReviewCapacityRequestID(evidence string) string {
	return fmt.Sprintf("%s%x", reviewCapacityPrefix, sha256.Sum256([]byte(evidence)))
}

type PendingReviewContinuation struct {
	TaskID     string `json:"task_id"`
	EvidenceID string `json:"evidence_id"`
	PriorGrant bool   `json:"prior_grant,omitempty"`
}

func requireReviewContinuationGrant(tx *sql.Tx, grant CoordinatorGrant) error {
	if !validWorkspaceWriterGrant(grant) || grant.CodexExecutable == "" || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return errors.New("review continuation requires the current managed native dispatch grant")
	}
	_, err := requireCoordinatorGrantBinding(tx, grant)
	return err
}

const acceptedReviewContinuation = `
	FROM review_continuations c JOIN tasks t ON t.id=c.task_id JOIN missions m ON m.id=t.mission_id
	WHERE m.project_id=?1 AND m.id=?2
	AND t.state='ACCEPTED' AND t.required_gate='INDEPENDENT_REVIEW'`

func (s *Store) CoordinatorPendingReviewContinuations(grant CoordinatorGrant) ([]PendingReviewContinuation, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := requireReviewContinuationGrant(tx, grant); err != nil {
		return nil, false, err
	}
	const limit = 8
	rows, err := tx.Query(`SELECT c.task_id,c.evidence_id,c.coordinator_session_id<>?3 OR c.grant_version<>?4`+acceptedReviewContinuation+`
		AND NOT EXISTS(SELECT 1 FROM mission_dispatch_batches b WHERE b.project_id=?1 AND b.mission_id=?2
			AND b.request_id=c.request_id AND b.coordinator_session_id=c.coordinator_session_id AND b.grant_version=c.grant_version
			AND b.artifact_evidence_id=c.evidence_id AND b.stop_reason<>'')
		ORDER BY 3,c.task_id LIMIT ?5`, grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var pending []PendingReviewContinuation
	for rows.Next() {
		if len(pending) == limit {
			return pending, true, nil
		}
		var item PendingReviewContinuation
		if err := rows.Scan(&item.TaskID, &item.EvidenceID, &item.PriorGrant); err != nil {
			return nil, false, err
		}
		pending = append(pending, item)
	}
	return pending, false, rows.Err()
}

func reviewCapacityAuthorized(tx *sql.Tx, grant CoordinatorGrant, request, evidence string) error {
	if err := requireReviewContinuationGrant(tx, grant); err != nil {
		return err
	}
	var capacity int
	err := tx.QueryRow(`SELECT c.capacity_limit`+acceptedReviewContinuation+`
		AND c.coordinator_session_id=?3 AND c.grant_version=?4 AND c.request_id=?5 AND c.evidence_id=?6`,
		grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, request, evidence).Scan(&capacity)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && capacity != grant.MaxConcurrency) {
		return errors.New("review capacity request has no matching approved continuation")
	}
	return err
}

func isReviewCapacityRequest(request string) bool {
	return strings.HasPrefix(request, reviewCapacityPrefix)
}
