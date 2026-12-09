package store

import (
	"database/sql"

	"agent-harness/internal/core"
)

// Delivery disposition does not change who produced an evidence claim. Include
// the exact directive whether it is pending, delivered, failed, or reconciled.
func hasNativeTaskDirective(tx *sql.Tx, a core.Assignment) (bool, error) {
	var native bool
	err := tx.QueryRow(nativeDirectiveBindings+`
		SELECT EXISTS(SELECT 1 FROM directive_bindings WHERE project_id IS NOT NULL
		AND task_id=? AND assignment_id=? AND generation=?)`, a.TaskID, a.ID, a.Generation).Scan(&native)
	return native, err
}
