package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"agent-harness/internal/core"
)

const reviewCapacityPrefix = "review-capacity-"

func ReviewCapacityRequestID(evidence string) string {
	return fmt.Sprintf("%s%x", reviewCapacityPrefix, sha256.Sum256([]byte(evidence)))
}

type PendingReviewContinuation struct {
	TaskID     string `json:"task_id"`
	EvidenceID string `json:"evidence_id"`
	PriorGrant bool   `json:"prior_grant,omitempty"`
	Unstarted  bool   `json:"unstarted_prior_grant,omitempty"`
}

type ReviewContinuationReadback struct {
	RequestID  string           `json:"request_id"`
	State      string           `json:"state"`
	Deliveries []map[string]any `json:"deliveries"`
}

// CoordinatorReviewContinuationReadback reads linked delivery receipts under
// the original recorded owner without replaying or adopting its dispatch.
func (s *Store) CoordinatorReviewContinuationReadback(grant CoordinatorGrant, evidence string) (ReviewContinuationReadback, error) {
	if err := validateCoordinatorIdentifier("evidence", evidence); err != nil {
		return ReviewContinuationReadback{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ReviewContinuationReadback{}, err
	}
	defer tx.Rollback()
	if err := requireReviewContinuationGrant(tx, grant); err != nil {
		return ReviewContinuationReadback{}, err
	}
	request := ReviewCapacityRequestID(evidence)
	var owner string
	var version, limit int
	if err := tx.QueryRow(`SELECT c.coordinator_session_id,c.grant_version,c.capacity_limit`+acceptedReviewContinuation+`
		AND c.request_id=?3 AND c.evidence_id=?4`, grant.ProjectID, grant.MissionID, request, evidence).Scan(&owner, &version, &limit); err != nil {
		return ReviewContinuationReadback{}, err
	}
	if limit < 1 || limit > instanceConcurrencyLimit || version < 1 || version > grant.Version ||
		validateCoordinatorIdentifier("original coordinator", owner) != nil {
		return ReviewContinuationReadback{}, errors.New("review continuation has invalid recorded authority")
	}
	result := ReviewContinuationReadback{RequestID: request, State: "UNRESERVED", Deliveries: []map[string]any{}}
	var batchOwner, nonce, batchEvidence, stop string
	var batchVersion, batchLimit int
	err = tx.QueryRow(`SELECT coordinator_session_id,grant_version,nonce,slot_limit,COALESCE(artifact_evidence_id,''),stop_reason
		FROM mission_dispatch_batches WHERE project_id=? AND mission_id=? AND request_id=?`, grant.ProjectID, grant.MissionID, request).
		Scan(&batchOwner, &batchVersion, &nonce, &batchLimit, &batchEvidence, &stop)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil || batchOwner != owner || batchVersion != version || batchLimit != limit || batchEvidence != evidence ||
		validateCoordinatorIdentifier("batch nonce", nonce) != nil {
		return ReviewContinuationReadback{}, errors.New("review continuation batch binding could not be verified")
	}
	result.State = "RESERVED"
	if stop != "" {
		result.State = "BATCH_FINALIZED"
	}
	for i := 1; i <= limit; i++ {
		delivery, err := readLinkedMissionDispatch(tx, grant.ProjectID, MissionDispatch{MissionID: grant.MissionID,
			RequestID: fmt.Sprintf("%s%s/%d", batchSlotPrefix, nonce, i), Coordinator: owner}, true)
		if err != nil {
			return ReviewContinuationReadback{}, err
		}
		if delivery != nil {
			delivery["slot"] = i
			result.Deliveries = append(result.Deliveries, delivery)
		}
	}
	return result, nil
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
	rows, err := tx.Query(`SELECT c.task_id,c.evidence_id,c.coordinator_session_id<>?3 OR c.grant_version<>?4,
		(c.coordinator_session_id<>?3 OR c.grant_version<>?4) AND NOT EXISTS(SELECT 1 FROM mission_dispatch_batches b
			WHERE b.project_id=?1 AND b.mission_id=?2 AND b.request_id=c.request_id)`+acceptedReviewContinuation+`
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
		if err := rows.Scan(&item.TaskID, &item.EvidenceID, &item.PriorGrant, &item.Unstarted); err != nil {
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
	var owner string
	var version int
	err := tx.QueryRow(`SELECT c.capacity_limit,c.coordinator_session_id,c.grant_version`+acceptedReviewContinuation+`
		AND c.request_id=?3 AND c.evidence_id=?4`, grant.ProjectID, grant.MissionID, request, evidence).Scan(&capacity, &owner, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("review capacity request has no matching approved continuation")
	}
	if err != nil {
		return err
	}
	if owner == grant.SessionID && version == grant.Version && capacity == grant.MaxConcurrency {
		return nil
	}
	if version >= grant.Version || capacity != grant.MaxConcurrency {
		return errors.New("review continuation requires the same approved capacity under a current grant")
	}
	// Rebind only before reservation. A reserved batch may already own native
	// side effects, even when its results are still empty.
	result, err := tx.Exec(`UPDATE review_continuations SET coordinator_session_id=?1,grant_version=?2
		WHERE request_id=?3 AND evidence_id=?4 AND coordinator_session_id=?5 AND grant_version=?6
		AND NOT EXISTS(SELECT 1 FROM mission_dispatch_batches WHERE project_id=?7 AND mission_id=?8 AND request_id=?3)`,
		grant.SessionID, grant.Version, request, evidence, owner, version, grant.ProjectID, grant.MissionID)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errors.New("prior review continuation already has a dispatch reservation")
	}
	_, err = tx.Exec(`INSERT INTO events(id,kind,task_id,payload,created_at)
		SELECT ?,'REVIEW_CONTINUATION_REBOUND',task_id,?,? FROM review_continuations WHERE evidence_id=?`,
		core.NewID(), Marshal(map[string]any{"project_id": grant.ProjectID, "mission_id": grant.MissionID, "evidence_id": evidence,
			"request_id": request, "prior_session_id": owner, "prior_grant_version": version,
			"coordinator_session_id": grant.SessionID, "grant_version": grant.Version}), time.Now().UTC().Format(time.RFC3339Nano), evidence)
	return err
}

func isReviewCapacityRequest(request string) bool {
	return strings.HasPrefix(request, reviewCapacityPrefix)
}
