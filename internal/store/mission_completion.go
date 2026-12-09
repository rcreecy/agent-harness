package store

import (
	"database/sql"
	"errors"
)

const maxCompletionDirectiveBytes = 16 << 10

var errUnattributedMissionDirective = errors.New("unresolved native directive scope could not be verified")

// missionCompletionBlockers evaluates terminal gates in the caller's write
// transaction. RECONCILED_UNKNOWN records an operator disposition while
// preserving uncertainty about delivery. It no longer represents an open effect.
func missionCompletionBlockers(tx *sql.Tx, projectID, missionID string) (map[string]int, error) {
	directives, err := countUnresolvedDirectives(tx, projectID, missionID, "")
	if err != nil {
		return nil, err
	}
	var findings int
	err = tx.QueryRow(`SELECT count(*) FROM findings f
		WHERE f.project_id=?1 AND f.impact IN ('P0','P1') AND f.status<>'DISPOSED'
		AND (f.task_id IS NULL OR f.task_id='' OR EXISTS (
			SELECT 1 FROM tasks t JOIN missions m ON m.id=t.mission_id
			WHERE t.id=f.task_id AND m.project_id=f.project_id AND m.id=?2
		))`, projectID, missionID).Scan(&findings)
	if err != nil {
		return nil, err
	}
	var provisions int
	if err := tx.QueryRow(`SELECT count(*) FROM native_worker_provisions
		WHERE project_id=? AND mission_id=? AND state IN ('PENDING','UNKNOWN')`, projectID, missionID).Scan(&provisions); err != nil {
		return nil, err
	}
	blockers := map[string]int{"unresolved_directives": directives, "blocking_findings": findings, "unresolved_worker_provisions": provisions}
	goal, err := unresolvedNativeGoalEffect(tx, projectID, missionID, "")
	if err != nil {
		return nil, err
	}
	if goal {
		blockers["unresolved_native_goal_effect"] = 1
	}
	return blockers, nil
}

func countUnresolvedDirectives(tx *sql.Tx, projectID, missionID, assignmentID string) (int, error) {
	var count int
	var unattributed bool
	// Resolve ownership from the persisted assignment, task, and mission. A
	// payload merely claiming a different project does not establish its scope.
	err := tx.QueryRow(`WITH unresolved AS (
		SELECT CASE WHEN typeof(payload)='text' AND length(CAST(payload AS BLOB))<=?1
			THEN CASE WHEN json_valid(payload) THEN payload ELSE '{}' END
			ELSE '{}' END AS safe_payload
		FROM outbox WHERE kind='TASK_DIRECTIVE'
			AND state IN ('PENDING','SUBMITTED_UNKNOWN','UNKNOWN','DELIVERED_UNKNOWN')
	), bindings AS (
		SELECT CASE WHEN json_type(safe_payload,'$.project_id')='text' THEN json_extract(safe_payload,'$.project_id') END AS project_id,
			CASE WHEN json_type(safe_payload,'$.task_id')='text' THEN json_extract(safe_payload,'$.task_id') END AS task_id,
			CASE WHEN json_type(safe_payload,'$.assignment_id')='text' THEN json_extract(safe_payload,'$.assignment_id') END AS assignment_id,
			CASE WHEN json_type(safe_payload,'$.generation')='integer' THEN json_extract(safe_payload,'$.generation') END AS generation,
			CASE WHEN json_type(safe_payload,'$.session_id')='text' THEN json_extract(safe_payload,'$.session_id') END AS session_id,
			(SELECT count(*) FROM json_each(safe_payload)
			 WHERE key IN ('project_id','task_id','assignment_id','generation','session_id'))=5 AS unique_identity_fields
		FROM unresolved
	)
	SELECT count(CASE WHEN m.id IS NOT NULL AND (?2='' OR m.project_id=?2) AND (?3='' OR m.id=?3)
		AND (?4='' OR a.id=?4) THEN 1 END), COALESCE(max(m.id IS NULL),0)
	FROM bindings b
	LEFT JOIN assignments a ON b.unique_identity_fields AND b.generation>0
		AND a.id=b.assignment_id AND a.task_id=b.task_id AND a.generation=b.generation AND a.session_id=b.session_id
	LEFT JOIN tasks t ON t.id=a.task_id
	LEFT JOIN missions m ON m.id=t.mission_id AND m.project_id=b.project_id`, maxCompletionDirectiveBytes, projectID, missionID, assignmentID).
		Scan(&count, &unattributed)
	if err != nil {
		return 0, err
	}
	if unattributed {
		return 0, errUnattributedMissionDirective
	}
	return count, nil
}
