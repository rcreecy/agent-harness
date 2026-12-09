package store

import (
	"database/sql"

	"agent-harness/internal/core"
)

// Native verification applies to native-required tasks, exact directives in
// any disposition, and older claims acquired by a provisioned worker.
func requiresNativeVerification(tx *sql.Tx, a core.Assignment) (bool, error) {
	var native bool
	err := tx.QueryRow(nativeDirectiveBindings+`
		SELECT EXISTS(SELECT 1 FROM directive_bindings WHERE project_id IS NOT NULL
		AND task_id=?1 AND assignment_id=?2 AND generation=?3)
		OR EXISTS(SELECT 1 FROM assignments a JOIN tasks t ON t.id=a.task_id LEFT JOIN sessions s ON s.id=a.session_id
		WHERE a.task_id=?1 AND a.id=?2 AND a.generation=?3 AND (t.native_required=1 OR NOT (`+noSocketNativeWorker+`)))`,
		a.TaskID, a.ID, a.Generation).Scan(&native)
	return native, err
}
