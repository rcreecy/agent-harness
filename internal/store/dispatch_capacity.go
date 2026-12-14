package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"agent-harness/internal/core"
)

const defaultProjectConcurrency = 2
const instanceConcurrencyLimit = 4
const projectConcurrencyKey = "project_concurrency/"

var errAssignmentCapacity = errors.New("assignment capacity exhausted")

type concurrencyPolicy struct {
	Limit   int
	Version int
}

func (p concurrencyPolicy) values() map[string]int {
	return map[string]int{"limit": p.Limit, "version": p.Version, "instance_limit": instanceConcurrencyLimit}
}

func (p concurrencyPolicy) encode() string {
	return fmt.Sprintf("%d:%d", p.Version, p.Limit)
}

func readProjectConcurrency(db interface {
	QueryRow(string, ...any) *sql.Row
}, projectID string) (concurrencyPolicy, error) {
	var raw sql.NullString
	err := db.QueryRow(`SELECT CASE WHEN length(CAST(value AS BLOB))<=32 THEN value END
		FROM runtime_state WHERE key=?`, projectConcurrencyKey+projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return concurrencyPolicy{Limit: defaultProjectConcurrency, Version: 1}, nil
	}
	if err != nil {
		return concurrencyPolicy{}, err
	}
	versionText, limitText, _ := strings.Cut(raw.String, ":")
	version, versionErr := strconv.Atoi(versionText)
	limit, limitErr := strconv.Atoi(limitText)
	policy := concurrencyPolicy{Limit: limit, Version: version}
	if !raw.Valid || versionErr != nil || limitErr != nil || version < 1 || limit < 1 || limit > instanceConcurrencyLimit || policy.encode() != raw.String {
		return concurrencyPolicy{}, errors.New("stored project concurrency policy is invalid")
	}
	return policy, nil
}

// ProjectConcurrency reports the configured policy independently of current usage.
func (s *Store) ProjectConcurrency(projectID string) (map[string]int, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return nil, err
	}
	policy, err := readProjectConcurrency(s.db, projectID)
	if err != nil {
		return nil, err
	}
	return policy.values(), nil
}

// SetProjectConcurrency changes the cap for future claims. Existing assignments
// remain owned even when active usage exceeds the new limit.
func (s *Store) SetProjectConcurrency(projectID string, expectedVersion, limit int) (map[string]int, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := setProjectConcurrency(tx, projectID, expectedVersion, limit)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func (s *Store) CoordinatorSetConcurrency(grant CoordinatorGrant, expectedVersion, limit int) (map[string]int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrant(tx, grant); err != nil {
		return nil, err
	}
	if limit > grant.MaxConcurrency {
		return nil, errors.New("concurrency exceeds the coordinator grant")
	}
	result, err := setProjectConcurrency(tx, grant.ProjectID, expectedVersion, limit)
	if err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

func setProjectConcurrency(tx *sql.Tx, projectID string, expectedVersion, limit int) (map[string]int, error) {
	if expectedVersion < 1 || limit < 1 || limit > instanceConcurrencyLimit {
		return nil, errors.New("concurrency requires a positive expected version and a limit from 1 through 4")
	}
	policy, err := readProjectConcurrency(tx, projectID)
	if err != nil {
		return nil, err
	}
	if policy.Version != expectedVersion {
		return nil, core.ErrStaleVersion
	}
	if policy.Limit == limit {
		return policy.values(), nil
	}
	if policy.Version == math.MaxInt {
		return nil, errors.New("project concurrency policy version is exhausted")
	}
	policy.Limit = limit
	policy.Version++
	if _, err := tx.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, projectConcurrencyKey+projectID, policy.encode()); err != nil {
		return nil, err
	}
	payload := Marshal(map[string]any{"project_id": projectID, "limit": policy.Limit, "version": policy.Version})
	if _, err := tx.Exec(`INSERT INTO events(id,kind,payload,created_at) VALUES(?,'PROJECT_CONCURRENCY_CHANGED',?,?)`,
		core.NewID(), payload, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	return policy.values(), nil
}

// assignmentCapacity reads the project count and effective cap in the caller's
// transaction. Include unresolved live assignments even if their owner is retired
// or their task/project linkage is missing from a legacy database.
func assignmentCapacity(tx *sql.Tx, projectID string) (active, limit int, err error) {
	return assignmentCapacityExcept(tx, projectID, "")
}

func assignmentCapacityExcept(tx *sql.Tx, projectID, reservation string) (active, limit int, err error) {
	policy, err := readProjectConcurrency(tx, projectID)
	if err != nil {
		return 0, 0, err
	}
	grant, err := readCoordinatorGrant(tx, projectID)
	if err != nil {
		return 0, 0, err
	}
	if grant.Active && (grant.WritableCodexProfile != "" || grant.SnapshotReviewerProfile != "") {
		policy.Limit = min(policy.Limit, grant.MaxConcurrency)
	}
	var total int
	err = tx.QueryRow(`SELECT count(*),count(CASE WHEN project_id=? THEN 1 END) FROM (
		SELECT m.project_id
		FROM assignments a LEFT JOIN tasks t ON t.id=a.task_id LEFT JOIN missions m ON m.id=t.mission_id
		WHERE a.state IN ('CLAIMED','ACTIVE','HANDOFF') AND NOT EXISTS(
			SELECT 1 FROM fresh_writer_contexts f WHERE f.settled_turn_id IS NOT NULL AND f.reservation_id IN (
				SELECT reservation_id FROM workspace_native_writers WHERE assignment_id=a.id
				UNION ALL SELECT reservation_id FROM workspace_native_reviewers WHERE assignment_id=a.id))
		UNION ALL
		SELECT p.project_id FROM fresh_writer_contexts f
		JOIN workspace_native_reviewers sr ON sr.reservation_id=f.reservation_id
		JOIN native_worker_provisions p ON p.id=f.reservation_id AND p.state='OBSERVED'
		JOIN assignments a ON a.id=sr.assignment_id AND a.generation=f.generation
		JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		WHERE `+freshAcceptedReviewerNeedsArchive+`
		UNION ALL
		SELECT p.project_id FROM fresh_writer_contexts f
		JOIN native_worker_provisions p ON p.id=f.reservation_id
		WHERE p.id<>? AND f.outbox_id IS NULL AND p.state<>'FAILED_DEFINITE'
		AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=p.id AND r.archived=1)
	)`, projectID, reservation).Scan(&total, &active)
	if err != nil {
		return 0, 0, err
	}
	return active, min(policy.Limit, max(0, instanceConcurrencyLimit-(total-active))), nil
}

const freshAcceptedReviewerNeedsArchive = `a.state='RELEASED' AND t.state='ACCEPTED' AND sr.archived=0
	AND f.started_turn_id IS NOT NULL AND f.settled_turn_id IS NULL`

func requireAssignmentCapacity(tx *sql.Tx, projectID, sessionID string) error {
	return requireAssignmentCapacityExcept(tx, projectID, sessionID, "")
}

func requireAssignmentCapacityExcept(tx *sql.Tx, projectID, sessionID, reservation string) error {
	active, limit, err := assignmentCapacityExcept(tx, projectID, reservation)
	if err != nil {
		return err
	}
	if active >= limit {
		return fmt.Errorf("%w: project or instance limit reached", errAssignmentCapacity)
	}
	var occupied bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments
		WHERE session_id=? AND state IN ('CLAIMED','ACTIVE','HANDOFF'))`, sessionID).Scan(&occupied)
	if err != nil {
		return err
	}
	if occupied {
		return fmt.Errorf("%w: session already owns a live assignment", errAssignmentCapacity)
	}
	return nil
}
