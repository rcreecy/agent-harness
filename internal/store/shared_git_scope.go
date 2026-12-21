package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var errSharedGitScopeUnconfirmed = errors.New("another mission's managed Git scope is unconfirmed")

// Cross-mission conflicts are scoped to the enrolled project. Do not expose
// peer task identities or file policies to a mission-specific mutation grant.
// Unaccepted captures and unknown native effects stay fenced until the exact
// managed route has settled and the task is accepted/superseded, or is archived.
func crossMissionGitPaths(tx *sql.Tx, grant CoordinatorGrant) ([]string, error) {
	const limit = 32
	rows, err := tx.Query(`SELECT DISTINCT t.id,`+committedArtifactPolicyColumns+`
		FROM workspace_native_writers ww
		JOIN native_worker_provisions worker ON worker.id=ww.reservation_id
		JOIN workspaces w ON w.id=ww.workspace_id AND w.project_id=worker.project_id AND w.mission_id=worker.mission_id
		JOIN tasks t ON t.id=ww.task_id AND t.mission_id=worker.mission_id
		LEFT JOIN committed_artifact_policies p ON p.task_id=t.id
		LEFT JOIN fresh_writer_contexts f ON f.reservation_id=worker.id
		WHERE worker.project_id=?2 AND worker.mission_id<>?3 AND w.strategy='GIT_WORKTREE'
		AND worker.state<>'FAILED_DEFINITE'
		AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements r WHERE r.reservation_id=worker.id AND r.finished_at IS NOT NULL)
		AND (t.state NOT IN ('ACCEPTED','SUPERSEDED') OR COALESCE(f.started_turn_id,'')='' OR f.settled_turn_id IS NOT f.started_turn_id)
		ORDER BY t.id LIMIT ?4`, committedArtifactPathMaxBytes, grant.ProjectID, grant.MissionID, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for count := 0; rows.Next(); count++ {
		if count == limit {
			return nil, errSharedGitScopeUnconfirmed
		}
		var task string
		var path, digest, scope sql.NullString
		if err := rows.Scan(&task, &path, &digest, &scope); err != nil {
			return nil, err
		}
		policy, err := storedCommittedArtifactPolicy(path, digest, scope)
		if err != nil {
			return nil, errSharedGitScopeUnconfirmed
		}
		paths = append(paths, gitPolicyPaths(policy)...)
	}
	return paths, rows.Err()
}

func gitPolicyPaths(policy committedArtifactPolicy) []string {
	if policy.OpenEnded == nil {
		return []string{policy.Path}
	}
	paths := make([]string, 0, len(policy.OpenEnded.Paths))
	for _, entry := range policy.OpenEnded.Paths {
		paths = append(paths, entry.Path)
	}
	return paths
}

func conflictingGitPath(policy committedArtifactPolicy, otherPaths []string) string {
	for _, path := range gitPolicyPaths(policy) {
		own := strings.Split(path, "/")
		for _, other := range otherPaths {
			peer := strings.Split(other, "/")
			overlap := true
			for i := range min(len(own), len(peer)) {
				if !strings.EqualFold(strings.TrimRight(own[i], " ."), strings.TrimRight(peer[i], " .")) {
					overlap = false
					break
				}
			}
			if overlap {
				return path
			}
		}
	}
	return ""
}

func requireCrossMissionGitScope(tx *sql.Tx, grant CoordinatorGrant, task string) error {
	var gate string
	if err := tx.QueryRow(`SELECT required_gate FROM tasks WHERE id=? AND mission_id=?`, task, grant.MissionID).Scan(&gate); err != nil {
		return err
	}
	paths, err := crossMissionGitPaths(tx, grant)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return nil
	}
	if gate != CommittedArtifactGate {
		return errSharedGitScopeUnconfirmed
	}
	policy, err := readCommittedArtifactPolicy(tx, task)
	if err != nil {
		return err
	}
	if path := conflictingGitPath(policy, paths); path != "" {
		return fmt.Errorf("shared Git path %q is held by unresolved work in another mission", path)
	}
	return nil
}
