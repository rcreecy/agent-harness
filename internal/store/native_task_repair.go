package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// AuthorizeNativeTaskRepair records one operator-authorized retry for a quarantined
// native assignment. The operator must independently settle the old directive
// and external writer effects before calling this method.
func (s *Store) AuthorizeNativeTaskRepair(projectID, taskID, outboxID, requestID, reason string, expectedVersion, generation int) (map[string]any, error) {
	if err := validateTaskBlockerTarget(projectID, taskID, expectedVersion); err != nil {
		return nil, err
	}
	for _, field := range []struct{ name, value string }{{"outbox", outboxID}, {"request", requestID}} {
		if err := validateBoundedIdentifier(field.name, field.value); err != nil {
			return nil, err
		}
	}
	if generation < 1 {
		return nil, errors.New("native repair requires the exact quarantined assignment generation")
	}
	if err := validateBlockerText("operator repair disposition", reason, 512); err != nil {
		return nil, err
	}
	var result map[string]any
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var priorTask, priorOutbox, priorReason, response string
		var priorGeneration, priorVersion int
		err = tx.QueryRow(`SELECT r.task_id,r.outbox_id,r.generation,r.expected_version,r.reason,r.response FROM native_task_repairs r
			WHERE r.project_id=? AND r.request_id=? AND NOT `+isReviewRepair,
			projectID, requestID).
			Scan(&priorTask, &priorOutbox, &priorGeneration, &priorVersion, &priorReason, &response)
		if err == nil {
			if priorTask != taskID || priorOutbox != outboxID || priorGeneration != generation || priorVersion != expectedVersion ||
				priorReason != reason || json.Unmarshal([]byte(response), &result) != nil {
				return errors.New("native repair request does not match its recorded disposition")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if strings.HasPrefix(requestID, reviewRepairRequestPrefix) {
			return errors.New("request ID is reserved for review repair")
		}
		task, err := readUnassignedBlockerTask(tx, projectID, "", taskID, expectedVersion)
		if err != nil {
			return err
		}
		blocker, err := readTaskBlocker(tx, taskID)
		if err != nil {
			return err
		}
		if task.generation != generation || blocker == nil || blocker.Cause != nativeRecoveryCause {
			return errors.New("native repair requires the current quarantine blocker")
		}
		var mode, assignmentID, sessionID string
		var nativeRequired, spent bool
		err = tx.QueryRow(nativeDirectiveBindings+`
			SELECT r.value,d.assignment_id,a.session_id,t.native_required,
				EXISTS(SELECT 1 FROM native_task_repairs WHERE task_id=t.id)
			FROM directive_bindings d JOIN assignments a ON a.id=d.assignment_id JOIN tasks t ON t.id=d.task_id
			JOIN runtime_state r ON r.key='dispatch_mode'
			WHERE d.id=? AND d.project_id=? AND d.task_id=? AND d.generation=? AND d.assignment_state='QUARANTINED'
				AND d.state IN ('RECONCILED_UNKNOWN','DELIVERED','FAILED_DEFINITE')`, outboxID, projectID, taskID, generation).
			Scan(&mode, &assignmentID, &sessionID, &nativeRequired, &spent)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("reconcile the exact quarantined directive before authorizing a retry")
		}
		if err != nil {
			return err
		}
		if mode != "PAUSED" || !nativeRequired || spent {
			return errors.New("native repair requires paused dispatch, a native-routed task and an unused repair budget")
		}
		count, err := countUnresolvedDirectives(tx, projectID, task.missionID, taskID)
		if err != nil {
			return err
		}
		var openInterrupt bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_turn_interrupts i WHERE i.project_id=? AND i.session_id=lower(?)
			AND `+openNativeInterrupts+`)`, projectID, sessionID).Scan(&openInterrupt); err != nil {
			return err
		}
		openGoal, err := unresolvedNativeGoalEffect(tx, projectID, "", sessionID)
		if err != nil {
			return err
		}
		if count != 0 || openInterrupt || openGoal {
			return errors.New("reconcile the previous worker's unresolved native effects before authorizing a retry")
		}
		var managedWriter, archivedForRepair bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers WHERE assignment_id=?1),
			EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN writable_worker_retirements r ON r.reservation_id=ww.reservation_id
			JOIN native_worker_provisions p ON p.id=ww.reservation_id JOIN sessions s ON s.id=p.native_session_id AND s.project_id=p.project_id
			WHERE ww.assignment_id=?1 AND r.repair_outbox_id=?2 AND r.finished_at IS NOT NULL AND s.status='RETIRED')`,
			assignmentID, outboxID).Scan(&managedWriter, &archivedForRepair); err != nil {
			return err
		}
		if managedWriter && !archivedForRepair {
			return errors.New("managed native repair requires a verified archive of the prior writer for the exact directive")
		}
		next, err := blockerPrerequisiteState(tx, taskID, task.missionID)
		if err != nil {
			return err
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		blocker.ResolvedAt, blocker.Resolution = now, reason
		change, err := tx.Exec(`UPDATE task_blockers SET resolved_at=?,resolution=? WHERE task_id=? AND blocked_version=? AND resolved_at IS NULL`,
			now, reason, taskID, blocker.BlockedVersion)
		if err != nil {
			return err
		}
		if changed, err := change.RowsAffected(); err != nil || changed != 1 {
			return errors.New("native repair blocker changed before authorization")
		}
		result, err = recordTaskBlockerTransition(tx, projectID, taskID, task, next, *blocker, "TASK_NATIVE_REPAIR_AUTHORIZED", now, nil)
		if err != nil {
			return err
		}
		result["outbox_id"], result["assignment_id"], result["request_id"] = outboxID, assignmentID, requestID
		if err := insertMissionEvent(tx, task.missionID, "NATIVE_REPAIR_DISPOSITION_RECORDED", map[string]any{
			"project_id": projectID, "task_id": taskID, "assignment_id": assignmentID, "outbox_id": outboxID,
			"generation": generation, "request_id": requestID, "actor": "operator",
		}); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO native_task_repairs(outbox_id,assignment_id,task_id,project_id,generation,expected_version,request_id,reason,response)
			VALUES(?,?,?,?,?,?,?,?,?)`, outboxID, assignmentID, taskID, projectID, generation, expectedVersion, requestID, reason, Marshal(result)); err != nil {
			return err
		}
		if err := requireNativeRepairClearance(tx, taskID); err != nil {
			return err
		}
		return tx.Commit()
	})
	return result, err
}
