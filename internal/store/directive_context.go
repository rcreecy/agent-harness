package store

import (
	"database/sql"
	"errors"

	"agent-harness/internal/core"
)

type DirectiveTaskContext struct {
	Objective        string                   `json:"objective"`
	RequiredGate     string                   `json:"required_gate"`
	Artifact         *committedArtifactPolicy `json:"committed_artifact_policy,omitempty"`
	Prerequisites    []DirectivePrerequisite  `json:"prerequisites,omitempty"`
	PrereqsTruncated bool                     `json:"prerequisites_truncated,omitempty"`
}

type DirectivePrerequisite struct {
	TaskID     string                   `json:"task_id"`
	State      string                   `json:"state"`
	Acceptance *taskAcceptance          `json:"acceptance,omitempty"`
	Artifact   *committedArtifactPolicy `json:"committed_artifact,omitempty"`
	Review     *directiveReviewArtifact `json:"review_artifact,omitempty"`
}

type directiveReviewArtifact struct {
	ID     string `json:"artifact_id"`
	Path   string `json:"relative_path"`
	SHA256 string `json:"sha256"`
	Shared bool   `json:"shared_with_dependents,omitempty"`
}

func readDirectiveTaskContext(tx *sql.Tx, taskID string) (DirectiveTaskContext, error) {
	var task DirectiveTaskContext
	var gate sql.NullString
	if err := tx.QueryRow(`SELECT substr(objective,1,1000),CASE WHEN length(CAST(required_gate AS BLOB))<=256 THEN required_gate END
		FROM tasks WHERE id=?`, taskID).Scan(&task.Objective, &gate); err != nil {
		return task, err
	}
	if !gate.Valid {
		return task, errors.New("assignment has an invalid evidence gate")
	}
	task.RequiredGate = gate.String
	if task.RequiredGate == CommittedArtifactGate {
		policy, err := readCommittedArtifactPolicy(tx, taskID)
		if err != nil && !errors.Is(err, errCommittedArtifactPolicyRequired) {
			return task, err
		}
		if err == nil {
			task.Artifact = &policy
		}
	}
	const limit = 32
	rows, err := tx.Query(`SELECT CASE WHEN length(CAST(p.id AS BLOB))<=256 THEN p.id END,
		CASE WHEN length(CAST(p.state AS BLOB))<=32 THEN p.state END,p.generation,
		CASE WHEN length(CAST(p.required_gate AS BLOB))<=256 THEN p.required_gate END,p.mission_id=t.mission_id
		FROM task_dependencies d JOIN tasks t ON t.id=d.task_id JOIN tasks p ON p.id=d.prerequisite_id
		WHERE t.id=? ORDER BY d.prerequisite_id LIMIT ?`, taskID, limit+1)
	if err != nil {
		return task, err
	}
	defer rows.Close()
	type prerequisite struct {
		id, state, gate string
		generation      int
	}
	var prerequisites []prerequisite
	for rows.Next() {
		if len(prerequisites) == limit {
			task.PrereqsTruncated = true
			break
		}
		var id, state, gate sql.NullString
		var generation int
		var sameMission bool
		if err := rows.Scan(&id, &state, &generation, &gate, &sameMission); err != nil {
			return task, err
		}
		if !sameMission || !id.Valid || !state.Valid || !gate.Valid {
			return task, errors.New("assignment prerequisite is outside its mission or has an invalid gate")
		}
		prerequisites = append(prerequisites, prerequisite{id.String, state.String, gate.String, generation})
	}
	if err := rows.Err(); err != nil {
		return task, err
	}
	if err := rows.Close(); err != nil {
		return task, err
	}
	for _, prerequisite := range prerequisites {
		item := DirectivePrerequisite{TaskID: prerequisite.id, State: prerequisite.state}
		if item.State == core.Accepted {
			acceptance, err := readTaskAcceptance(tx, item.TaskID, prerequisite.generation, prerequisite.gate)
			if err != nil {
				return task, err
			}
			item.Acceptance = &acceptance
			if acceptance.Status == "RECORDED" {
				switch prerequisite.gate {
				case CommittedArtifactGate:
					policy, err := readCommittedArtifactPolicy(tx, item.TaskID)
					if err != nil {
						return task, err
					}
					item.Artifact = &policy
				case IndependentReviewGate:
					item.Review, err = readDirectiveReviewArtifact(tx, item.TaskID, acceptance)
					if err != nil {
						return task, err
					}
				}
			}
		}
		task.Prerequisites = append(task.Prerequisites, item)
	}
	return task, nil
}

func readDirectiveReviewArtifact(tx *sql.Tx, taskID string, acceptance taskAcceptance) (*directiveReviewArtifact, error) {
	var artifact directiveReviewArtifact
	err := tx.QueryRow(`SELECT ar.id,ar.relative_path,ar.sha256,
		CASE WHEN length(CAST(review.payload AS BLOB))<=8192 AND json_valid(review.payload)
		THEN COALESCE(json_type(review.payload,'$.share_with_dependents')='true',0) ELSE 0 END FROM events a
		JOIN events review ON review.task_id=a.task_id AND review.assignment_id=a.assignment_id AND review.generation=a.generation
			AND review.created_at=a.created_at AND review.kind='REVIEW_ATTESTED'
		JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id
		JOIN artifact_manifest ar ON ar.task_id=a.task_id AND ar.project_id=m.project_id
		WHERE a.id=? AND a.task_id=? AND a.kind='TASK_ACCEPTED'
		AND CASE WHEN length(CAST(review.payload AS BLOB))<=8192 AND json_valid(review.payload) THEN
			json_extract(review.payload,'$.evidence_id')=? AND json_extract(review.payload,'$.revision')=?
			AND json_extract(review.payload,'$.artifact_id')=ar.id AND json_extract(review.payload,'$.artifact_sha256')=ar.sha256 END
		AND length(CAST(ar.id AS BLOB))<=256 AND length(CAST(ar.relative_path AS BLOB))<=1024
		AND length(CAST(ar.sha256 AS BLOB))=64`, acceptance.EventID, taskID, acceptance.EvidenceID, acceptance.Revision).
		Scan(&artifact.ID, &artifact.Path, &artifact.SHA256, &artifact.Shared)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &artifact, nil
}
