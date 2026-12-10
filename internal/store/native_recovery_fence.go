package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"agent-harness/internal/core"
)

const maxCompletionDirectiveBytes = 16 << 10
const nativeRecoveryCause = "NATIVE_REPAIR_REQUIRED"

var errNativeRepairRequired = errors.New("task has a quarantined native directive and requires an explicit native repair disposition")

// Match a directive to the persisted assignment and its project. Keep invalid
// bindings visible to terminal reconciliation without giving their claims scope.
const nativeDirectiveBindings = `
WITH directives AS (
	SELECT id,state,created_at,CASE WHEN typeof(payload)='text'
		AND length(CAST(payload AS BLOB))<=16*1024 AND json_valid(payload)
		THEN payload END AS payload
	FROM outbox WHERE kind='TASK_DIRECTIVE'
), directive_bindings AS (
	SELECT d.id,d.state,d.created_at,a.id AS assignment_id,a.task_id,a.state AS assignment_state,
		a.generation,m.id AS mission_id,m.project_id
	FROM directives d
	LEFT JOIN assignments a ON a.id=json_extract(d.payload,'$.assignment_id')
		AND json_type(d.payload,'$.assignment_id')='text'
		AND a.task_id=json_extract(d.payload,'$.task_id')
		AND json_type(d.payload,'$.task_id')='text'
		AND a.generation=json_extract(d.payload,'$.generation') AND json_type(d.payload,'$.generation')='integer' AND a.generation>0
		AND a.session_id=json_extract(d.payload,'$.session_id')
		AND json_type(d.payload,'$.session_id')='text'
		AND (SELECT count(*) FROM json_each(d.payload)
			WHERE key IN ('project_id','task_id','assignment_id','generation','session_id'))=5
	LEFT JOIN tasks t ON t.id=a.task_id
	LEFT JOIN missions m ON m.id=t.mission_id AND m.project_id=json_extract(d.payload,'$.project_id')
		AND json_type(d.payload,'$.project_id')='text'
)`

// READY rows left by legacy recovery must not be advertised or selected.
const noQuarantinedNativeDirective = `t.id NOT IN (` + nativeDirectiveBindings + `
	SELECT d.task_id FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id
	WHERE d.assignment_state='QUARANTINED' AND d.mission_id IS NOT NULL
	AND NOT EXISTS(SELECT 1 FROM native_task_repairs r WHERE r.outbox_id=d.id AND r.assignment_id=d.assignment_id
		AND r.task_id=d.task_id AND r.project_id=d.project_id AND r.generation=d.generation
		AND d.state IN ('RECONCILED_UNKNOWN','DELIVERED','FAILED_DEFINITE')
		AND NOT EXISTS(SELECT 1 FROM native_turn_interrupts i
			WHERE i.project_id=d.project_id AND i.session_id=lower(a.session_id) AND ` + openNativeInterrupts + `)
		AND NOT EXISTS(SELECT 1 FROM idempotency original
			WHERE original.scope='` + nativeGoalPauseScope + `'||d.project_id AND ` + uncertainNativeGoalSQL + `
			AND json_extract(original.response,'$.session_id')=lower(a.session_id)
			AND NOT EXISTS(SELECT 1 FROM idempotency disposition WHERE disposition.scope='` + nativeGoalReconcileScope + `'||d.project_id
				AND disposition.request_id=original.request_id))))`

func requireNativeRepairClearance(tx *sql.Tx, taskID string) error {
	var clear bool
	if err := tx.QueryRow(`SELECT `+noQuarantinedNativeDirective+` FROM tasks t WHERE t.id=?`, taskID).Scan(&clear); err != nil {
		return err
	}
	if !clear {
		return errNativeRepairRequired
	}
	return nil
}

type nativeRecoveryEffect struct {
	OutboxID     string `json:"outbox_id"`
	State        string `json:"state"`
	AssignmentID string `json:"assignment_id"`
	Generation   int    `json:"generation"`
}

func recoverNativeDirectives(tx *sql.Tx, projectID, taskID, assignmentID string) (int, *nativeRecoveryEffect, error) {
	changed, err := tx.Exec(nativeDirectiveBindings+`
		UPDATE outbox SET state='UNKNOWN' WHERE id IN (
			SELECT id FROM directive_bindings WHERE project_id=? AND assignment_id=?
			AND state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN')
		)`, projectID, assignmentID)
	if err != nil {
		return 0, nil, err
	}
	unknown, err := changed.RowsAffected()
	if err != nil {
		return 0, nil, err
	}
	var effect nativeRecoveryEffect
	err = tx.QueryRow(nativeDirectiveBindings+`
		SELECT id,state,assignment_id,generation FROM directive_bindings
		WHERE project_id=? AND task_id=? AND assignment_state='QUARANTINED'
		ORDER BY generation DESC,created_at DESC,id DESC LIMIT 1`, projectID, taskID).
		Scan(&effect.OutboxID, &effect.State, &effect.AssignmentID, &effect.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return int(unknown), nil, nil
	}
	if err != nil {
		return 0, nil, err
	}
	return int(unknown), &effect, nil
}

func insertNativeRecoveryBlocker(tx *sql.Tx, taskID string, version int, effect nativeRecoveryEffect, now time.Time) (TaskBlocker, error) {
	blocker := TaskBlocker{
		TaskID: taskID, BlockedVersion: version, PreviousState: core.Assigned, Cause: nativeRecoveryCause,
		Detail:           fmt.Sprintf("Native directive %s (%s) for assignment %s generation %d requires repair", effect.OutboxID, effect.State, effect.AssignmentID, effect.Generation),
		UnblockCondition: "An explicit native repair disposition for the prior directive is required",
		OpenedAt:         now.Format(time.RFC3339Nano),
	}
	_, err := tx.Exec(`INSERT INTO task_blockers(task_id,blocked_version,previous_state,cause,detail,unblock_condition,opened_at)
		VALUES(?,?,?,?,?,?,?)`, taskID, version, blocker.PreviousState, blocker.Cause, blocker.Detail, blocker.UnblockCondition, blocker.OpenedAt)
	return blocker, err
}
