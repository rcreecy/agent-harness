package store

import (
	"database/sql"
	"errors"

	"agent-harness/internal/core"
)

type DirectiveTaskContext struct {
	Execution         *DirectiveExecutionContext `json:"execution,omitempty"`
	SnapshotCapture   *DirectiveSnapshotCapture  `json:"snapshot_capture,omitempty"`
	WorkspaceStrategy string                     `json:"workspace_strategy,omitempty"`
	DeliverablePath   string                     `json:"deliverable_path,omitempty"`
	Objective         string                     `json:"objective"`
	RequiredGate      string                     `json:"required_gate"`
	AgentDefinition   *AgentDefinition           `json:"agent_definition,omitempty"`
	SnapshotRevision  string                     `json:"snapshot_revision,omitempty"`
	ReviewRepair      *ReviewRepairContext       `json:"review_repair,omitempty"`
	CaptureRepair     *CaptureRepairContext      `json:"capture_repair,omitempty"`
	Artifact          *committedArtifactPolicy   `json:"committed_artifact_policy,omitempty"`
	Prerequisites     []DirectivePrerequisite    `json:"prerequisites,omitempty"`
	PrereqsTruncated  bool                       `json:"prerequisites_truncated,omitempty"`
}

type DirectiveExecutionContext struct {
	Version         int    `json:"version"`
	Mission         string `json:"mission_objective"`
	PolicyVersion   int    `json:"policy_version"`
	Workflow        string `json:"workflow"`
	WorkflowVersion int    `json:"workflow_version"`
	WorkstreamID    string `json:"workstream_id,omitempty"`
	Workspace       string `json:"workspace"`
	BaseRevision    string `json:"base_revision"`
}

type DirectiveSnapshotCapture struct {
	SourceWorkspaceID    string `json:"source_workspace_id,omitempty"`
	SourceTaskID         string `json:"source_task_id"`
	Path                 string `json:"relative_path"`
	SHA256               string `json:"sha256"`
	OpenEndedScope       string `json:"open_ended_scope,omitempty"`
	OpenEndedMeasurement string `json:"open_ended_measurement,omitempty"`
}

type DirectivePrerequisite struct {
	TaskID      string                         `json:"task_id"`
	State       string                         `json:"state"`
	Acceptance  *taskAcceptance                `json:"acceptance,omitempty"`
	Artifact    *committedArtifactPolicy       `json:"committed_artifact,omitempty"`
	Review      *directiveReviewArtifact       `json:"review_artifact,omitempty"`
	Deliverable *DirectiveDirectoryDeliverable `json:"directory_deliverable,omitempty"`
}

type DirectiveDirectoryDeliverable struct {
	ID     string `json:"deliverable_id"`
	SHA256 string `json:"sha256"`
}

type directiveReviewArtifact struct {
	ID        string `json:"artifact_id"`
	Path      string `json:"relative_path,omitempty"`
	SHA256    string `json:"sha256"`
	Shared    bool   `json:"shared_with_dependents,omitempty"`
	Submitted bool   `json:"submitted_artifact,omitempty"`
}

func readDirectiveTaskContext(tx *sql.Tx, taskID string) (DirectiveTaskContext, error) {
	var task DirectiveTaskContext
	var gate sql.NullString
	var generation int
	if err := tx.QueryRow(`SELECT substr(objective,1,1000),CASE WHEN length(CAST(required_gate AS BLOB))<=256 THEN required_gate END,generation
		FROM tasks WHERE id=?`, taskID).Scan(&task.Objective, &gate, &generation); err != nil {
		return task, err
	}
	if !gate.Valid {
		return task, errors.New("assignment has an invalid evidence gate")
	}
	task.RequiredGate = gate.String
	definition, err := readTaskAgentDefinition(tx, taskID)
	if err != nil {
		return task, err
	}
	task.AgentDefinition = definition
	task.CaptureRepair, err = readCaptureRepairContext(tx, taskID)
	if err != nil {
		return task, err
	}
	err = tx.QueryRow(`SELECT w.strategy FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
		JOIN assignments a ON a.id=ww.assignment_id WHERE a.task_id=? AND a.generation=? AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')`,
		taskID, generation).Scan(&task.WorkspaceStrategy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return task, err
	}
	if task.WorkspaceStrategy == "ARTIFACT_DIRECTORY" {
		task.DeliverablePath = DirectoryDeliverableName
	}
	var snapshotWorkspaceID string
	err = tx.QueryRow(`SELECT w.base_revision,w.id FROM workspace_native_reviewers r
		JOIN workspaces w ON w.id=r.workspace_id JOIN assignments a ON a.id=r.assignment_id
		WHERE a.task_id=? AND a.generation=? AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')`,
		taskID, generation).Scan(&task.SnapshotRevision, &snapshotWorkspaceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return task, err
	}
	if task.SnapshotRevision != "" && !reviewRevisionPattern.MatchString(task.SnapshotRevision) {
		return task, errors.New("assignment snapshot has an invalid revision")
	}
	if task.SnapshotRevision != "" {
		task.SnapshotCapture, err = readDirectiveSnapshotCapture(tx, snapshotWorkspaceID, taskID)
		if err != nil {
			return task, err
		}
	}
	if task.RequiredGate == IndependentReviewGate && generation > 1 {
		task.ReviewRepair, err = readReviewRepairContext(tx, taskID, generation)
		if err != nil {
			return task, err
		}
	}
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
					item.Deliverable, err = readSharedDirectoryReference(tx, item.TaskID, acceptance)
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

func readDirectiveSnapshotCapture(tx *sql.Tx, workspaceID, taskID string) (*DirectiveSnapshotCapture, error) {
	var capture DirectiveSnapshotCapture
	var revision, captureRevision, project, mission string
	err := tx.QueryRow(`SELECT c.workspace_id,c.task_id,c.path,c.sha256,w.base_revision,p.revision,w.project_id,w.mission_id,
		COALESCE(substr(policy.open_ended_scope,1,4097),''),COALESCE(substr(c.open_ended_measurement,1,8193),'')
		FROM coordinator_capture_snapshot_requests s
		JOIN workspaces w ON w.id=s.workspace_id AND w.project_id=s.project_id AND w.mission_id=s.mission_id
		JOIN workspace_artifact_captures c ON c.workspace_id=s.source_workspace_id
		JOIN workspace_candidates p ON p.workspace_id=c.workspace_id AND p.state='PRESERVED'
		LEFT JOIN committed_artifact_policies policy ON policy.task_id=c.task_id
		WHERE s.workspace_id=? AND s.review_task_id=?`, workspaceID, taskID).
		Scan(&capture.SourceWorkspaceID, &capture.SourceTaskID, &capture.Path, &capture.SHA256, &revision, &captureRevision, &project, &mission, &capture.OpenEndedScope, &capture.OpenEndedMeasurement)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if capture.OpenEndedScope != "" {
		if _, err := (WorkspaceArtifactCapture{ScopeJSON: capture.OpenEndedScope, MeasurementJSON: capture.OpenEndedMeasurement,
			Revision: captureRevision, SHA256: capture.SHA256}).OpenEndedMeasurement(); err != nil {
			return nil, err
		}
	}
	if revision != captureRevision {
		source, err := scanWorkspace(tx.QueryRow(`SELECT `+workspaceColumns+` FROM workspaces WHERE id=? AND project_id=? AND mission_id=?`,
			capture.SourceWorkspaceID, project, mission))
		if err != nil {
			return nil, err
		}
		artifact, found, err := readWorkspaceArtifactCapture(tx, source)
		if err != nil || !found {
			return nil, errors.New("combined snapshot has no preserved source capture")
		}
		if _, err := readBoundCaptureSnapshotSource(tx, Workspace{ID: workspaceID, BaseRevision: revision}, source, artifact, taskID); err != nil {
			return nil, err
		}
	}
	return &capture, nil
}

func readDirectiveReviewArtifact(tx *sql.Tx, taskID string, acceptance taskAcceptance) (*directiveReviewArtifact, error) {
	var artifact directiveReviewArtifact
	var path, digest sql.NullString
	err := tx.QueryRow(`WITH decision AS (
		SELECT a.task_id, m.project_id, CASE WHEN length(CAST(review.payload AS BLOB))<=8192 AND json_valid(review.payload) THEN review.payload END AS proof
		FROM events a
		JOIN events review ON review.task_id=a.task_id AND review.assignment_id=a.assignment_id AND review.generation=a.generation
			AND review.created_at=a.created_at AND review.kind='REVIEW_ATTESTED'
		JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id
		WHERE a.id=?1 AND a.task_id=?2 AND a.kind='TASK_ACCEPTED')
		SELECT json_extract(proof,'$.artifact_id'),
			CASE WHEN length(CAST(ar.relative_path AS BLOB))<=1024 THEN ar.relative_path END,
			COALESCE(ar.sha256,submitted.sha256), COALESCE(json_type(proof,'$.share_with_dependents')='true',0),
			COALESCE(json_type(proof,'$.submitted_artifact')='true',0)
		FROM decision
		LEFT JOIN artifact_manifest ar ON COALESCE(json_type(proof,'$.submitted_artifact')='true',0)=0
			AND ar.task_id=decision.task_id AND ar.project_id=decision.project_id AND ar.id=json_extract(proof,'$.artifact_id')
		LEFT JOIN native_review_artifacts submitted ON json_type(proof,'$.submitted_artifact')='true'
			AND submitted.evidence_id=?3 AND submitted.evidence_id=json_extract(proof,'$.artifact_id')
		WHERE json_extract(proof,'$.evidence_id')=?3 AND json_extract(proof,'$.revision')=?4
		AND length(CAST(json_extract(proof,'$.artifact_id') AS BLOB))<=256
		AND COALESCE(ar.sha256,submitted.sha256)=json_extract(proof,'$.artifact_sha256')`, acceptance.EventID, taskID, acceptance.EvidenceID, acceptance.Revision).
		Scan(&artifact.ID, &path, &digest, &artifact.Shared, &artifact.Submitted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !reviewDigestPattern.MatchString(digest.String) || (!artifact.Submitted && !path.Valid) {
		return nil, nil
	}
	artifact.Path, artifact.SHA256 = path.String, digest.String
	return &artifact, nil
}
