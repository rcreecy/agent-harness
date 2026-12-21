package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"agent-harness/internal/core"
)

type FreshWorkItem struct {
	TaskID              string             `json:"task_id"`
	ExpectedVersion     int                `json:"expected_version"`
	Priority            int                `json:"priority"`
	Objective           string             `json:"objective"`
	WorkstreamID        string             `json:"workstream_id,omitempty"`
	Profile             AgentDefinitionRef `json:"agent_definition"`
	WorkspaceStrategy   string             `json:"workspace_strategy"`
	BaseRevision        string             `json:"base_revision,omitempty"`
	PreparedWorkspaceID string             `json:"prepared_workspace_id,omitempty"`
	SourceWorkspaceID   string             `json:"source_workspace_id,omitempty"`
	CaptureSnapshot     *FreshWorkSnapshot `json:"capture_snapshot,omitempty"`
}

type FreshWorkSnapshot struct {
	WorkspaceID       string `json:"workspace_id"`
	SourceWorkspaceID string `json:"source_workspace_id"`
	Revision          string `json:"revision"`
	State             string `json:"state"`
	PrepareRequestID  string `json:"prepare_request_id,omitempty"`
	directory         string
}

type FreshWorkBlock struct {
	TaskID               string `json:"task_id"`
	Cause                string `json:"cause"`
	ConflictPath         string `json:"conflict_path,omitempty"`
	RepairTaskID         string `json:"repair_task_id,omitempty"`
	IntegrationTargetRef string `json:"integration_target_ref,omitempty"`
}

type FreshWork struct {
	State                        string                        `json:"state"`
	Tasks                        []FreshWorkItem               `json:"tasks,omitempty"`
	Blocked                      []FreshWorkBlock              `json:"blocked,omitempty"`
	Truncated                    bool                          `json:"truncated,omitempty"`
	WorkspaceReservationCapacity *WorkspaceReservationCapacity `json:"workspace_reservation_capacity,omitempty"`
}

// CoordinatorFreshWork ranks durable task choices without requiring an idle
// session. Workspace and effective native permissions are checked at launch.
func (s *Store) CoordinatorFreshWork(grant CoordinatorGrant, writers, reviewers bool) (FreshWork, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return FreshWork{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return FreshWork{}, err
	}
	writers = writers && grant.FreshWriterDelegated()
	reviewers = reviewers && grant.SnapshotReviewerProfile != ""
	if grant.NativeSocket == "" || grant.CodexExecutable == "" || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() ||
		(!writers && !reviewers) {
		return FreshWork{}, errors.New("fresh work readback requires delegated native launch")
	}
	if mission.status == core.MissionPaused {
		return FreshWork{State: "MISSION_PAUSED"}, nil
	}
	if mission.status != core.MissionActive && mission.status != core.MissionBlocked {
		return FreshWork{State: "MISSION_UNAVAILABLE"}, nil
	}
	result := FreshWork{State: "NONE"}
	if grant.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(grant) {
		capacity, err := readWorkspaceReservationCapacity(tx, grant.ProjectID, grant.MissionID)
		if err != nil {
			return FreshWork{}, err
		}
		result.WorkspaceReservationCapacity = &capacity
	}
	var mode string
	var unresolved bool
	if err := tx.QueryRowContext(ctx, `SELECT (SELECT value FROM runtime_state WHERE key='dispatch_mode'),
		EXISTS(SELECT 1 FROM native_worker_provisions p WHERE p.project_id=? AND p.mission_id=? AND p.state IN ('PENDING','UNKNOWN')
			AND NOT EXISTS(SELECT 1 FROM workspace_native_writers w WHERE w.reservation_id=p.id)
			AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.reservation_id=p.id))`,
		grant.ProjectID, grant.MissionID).Scan(&mode, &unresolved); err != nil {
		return FreshWork{}, err
	}
	if mode != "ENABLED" {
		result.State = "DISPATCH_DISABLED"
		return result, nil
	}
	budget, err := readNativeProvisionBudget(tx, grant)
	if err != nil {
		return FreshWork{}, err
	}
	if budget.Remaining == 0 {
		result.State = "PROVISION_BUDGET_EXHAUSTED"
		return result, nil
	}
	active, limit, err := assignmentCapacity(tx, grant.ProjectID)
	if err != nil {
		return FreshWork{}, err
	}
	if active >= limit {
		result.State = "CAPACITY_EXHAUSTED"
		return result, nil
	}
	const pageSize = 8
	const scanLimit = 32
	const strategy = `CASE WHEN t.required_role='reviewer' THEN 'READ_ONLY_SNAPSHOT'
		WHEN t.required_gate='COMMITTED_ARTIFACT' THEN 'GIT_WORKTREE' ELSE 'ARTIFACT_DIRECTORY' END`
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.version,t.priority,COALESCE(tw.workstream_id,''),t.required_role,t.generation+1,
		COALESCE(i.definition_name,''),COALESCE(i.definition_version,0),`+strategy+`
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		LEFT JOIN task_workstreams tw ON tw.task_id=t.id
		LEFT JOIN task_profile_pins pin ON pin.task_id=t.id AND pin.project_id=m.project_id
		LEFT JOIN team_stage_tasks st ON st.task_id=t.id
		LEFT JOIN team_instances i ON i.id=st.team_id AND i.project_id=m.project_id AND i.mission_id=m.id
		LEFT JOIN team_definitions d ON d.project_id=i.project_id AND d.name=i.definition_name AND d.version=i.definition_version
		LEFT JOIN json_each(d.definition) stage ON json_extract(stage.value,'$.id')=st.stage_id
		LEFT JOIN capture_repairs repair ON repair.task_id=t.id
		LEFT JOIN workspaces source ON source.id=repair.source_workspace_id
		JOIN agent_definitions ad ON ad.project_id=m.project_id AND ad.role=t.required_role
			AND ad.name=CASE WHEN st.task_id IS NULL THEN pin.name ELSE json_extract(stage.value,'$.agent_definition.name') END
			AND ad.version=CASE WHEN st.task_id IS NULL THEN pin.version ELSE json_extract(stage.value,'$.agent_definition.version') END
		WHERE m.project_id=?1 AND m.id=?2 AND t.state='READY' AND `+noDispatchHold+` AND `+noQuarantinedNativeDirective+`
		AND COALESCE(json_extract(stage.value,'$.fresh_workspace'),`+strategy+`)=`+strategy+`
		AND (repair.task_id IS NULL OR (?8 AND source.project_id=m.project_id AND source.mission_id=m.id AND source.base_revision=?9))
		AND NOT EXISTS(SELECT 1 FROM task_dependencies q JOIN tasks p ON p.id=q.prerequisite_id
			WHERE q.task_id=t.id AND (p.state<>'ACCEPTED' OR p.mission_id<>t.mission_id))
		AND NOT EXISTS(SELECT 1 FROM assignments a WHERE a.task_id=t.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		AND ((?3 AND t.required_role='implementation' AND `+noWritableWorkerFence+`
			AND ((?4 AND t.required_gate='COMMITTED_ARTIFACT' AND EXISTS(SELECT 1 FROM committed_artifact_policies p WHERE p.task_id=t.id))
				OR (?5 AND t.required_gate='INDEPENDENT_REVIEW'))
			AND NOT EXISTS(SELECT 1 FROM workspace_native_writers other JOIN native_worker_provisions p ON p.id=other.reservation_id
				WHERE other.task_id=t.id AND p.state<>'FAILED_DEFINITE' AND `+unreleasedWorkspaceTaskRoute+`))
		OR (?6 AND t.required_role='reviewer' AND t.required_gate='INDEPENDENT_REVIEW' AND t.native_required=1
			AND COALESCE(json_extract(stage.value,'$.max_review_repairs'),0)=0
			AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r JOIN native_worker_provisions p ON p.id=r.reservation_id
				WHERE r.task_id=t.id AND r.archived=0 AND p.state<>'FAILED_DEFINITE')))
		ORDER BY t.priority DESC,rtrim(t.created_at,'Z'),t.id LIMIT ?7`,
		grant.ProjectID, grant.MissionID, writers && !unresolved, grant.AllowWorkspaceCapture,
		grant.AllowArtifactWorkspace && grant.WorkspacePrepareRoot != "", reviewers, scanLimit+1,
		mission.status == core.MissionActive && grant.SnapshotReviewerProfile != "" && grant.WorkspacePrepareRoot != "" &&
			validWorkspacePreparationGrant(grant), grant.WorkspacePrepareBase)
	if err != nil {
		return FreshWork{}, err
	}
	defer rows.Close()
	type candidate struct {
		FreshWorkItem
		Role            string
		Generation      int
		Workflow        string
		WorkflowVersion int
	}
	candidates := make([]candidate, 0, scanLimit)
	block := func(entry FreshWorkBlock) {
		if len(result.Blocked) < pageSize {
			result.Blocked = append(result.Blocked, entry)
		} else {
			result.Truncated = true
		}
	}
	for rows.Next() {
		if len(candidates) == scanLimit {
			result.Truncated = true
			break
		}
		var item candidate
		if err := rows.Scan(&item.TaskID, &item.ExpectedVersion, &item.Priority, &item.WorkstreamID, &item.Role, &item.Generation,
			&item.Workflow, &item.WorkflowVersion, &item.WorkspaceStrategy); err != nil {
			return FreshWork{}, err
		}
		candidates = append(candidates, item)
	}
	if err := rows.Err(); err != nil {
		return FreshWork{}, err
	}
	if err := rows.Close(); err != nil {
		return FreshWork{}, err
	}
	var prepared []Workspace
	preparedWriters := writers && !unresolved && grant.WorkspacePrepareRoot != "" && validWorkspacePreparationGrant(grant)
	preparedReviewers := reviewers && grant.AllowsBaseSnapshot()
	if preparedWriters || preparedReviewers {
		prepared, err = readPreparedFreshWorkspaces(ctx, tx, grant, preparedWriters, preparedReviewers)
		if err != nil {
			return FreshWork{}, err
		}
	}
	var peerPaths []string
	var peerScopeErr error
	peerScopeRead := false
	for _, item := range candidates {
		if len(result.Tasks) == pageSize {
			result.Truncated = true
			break
		}
		if err := ctx.Err(); err != nil {
			return FreshWork{}, err
		}
		context, stage, err := readFreshTaskInputs(tx, item.TaskID, item.Role)
		if errors.Is(err, errFreshInputsUnavailable) {
			block(FreshWorkBlock{TaskID: item.TaskID, Cause: "PINNED_INPUTS_UNAVAILABLE"})
			continue
		}
		if errors.Is(err, errFreshShareUnavailable) {
			block(FreshWorkBlock{TaskID: item.TaskID, Cause: "REQUIRED_SHARE_UNAVAILABLE"})
			continue
		}
		if err != nil {
			return FreshWork{}, err
		}
		if stage != nil && stage.FreshWorkspace != "" && stage.FreshWorkspace != item.WorkspaceStrategy {
			block(FreshWorkBlock{TaskID: item.TaskID, Cause: "WORKFLOW_WORKSPACE_UNAVAILABLE"})
			continue
		}
		item.Profile, item.Objective = context.AgentDefinition.AgentDefinitionRef, context.Objective
		canUsePreparedWorkspace := item.Role == core.RoleImplementation
		switch item.WorkspaceStrategy {
		case "GIT_WORKTREE":
			if context.Artifact == nil {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "ARTIFACT_POLICY_UNAVAILABLE"})
				continue
			}
			if context.Artifact.OpenEnded != nil && grant.authorizeOpenEndedGit(context.Artifact) != nil {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "OPEN_ENDED_SCOPE_UNAVAILABLE"})
				continue
			}
			if !peerScopeRead {
				peerPaths, peerScopeErr = crossMissionGitPaths(tx, grant)
				peerScopeRead = true
			}
			if errors.Is(peerScopeErr, errSharedGitScopeUnconfirmed) {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "SHARED_GIT_SCOPE_UNCONFIRMED"})
				continue
			}
			if peerScopeErr != nil {
				return FreshWork{}, peerScopeErr
			}
			if path := conflictingGitPath(*context.Artifact, peerPaths); path != "" {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "SHARED_GIT_PATH_HELD", ConflictPath: path})
				continue
			}
			item.BaseRevision = grant.WorkspacePrepareBase
			if context.CaptureRepair != nil {
				source, _, err := captureRepairSource(tx, grant, *context.CaptureRepair)
				if err != nil {
					block(FreshWorkBlock{TaskID: item.TaskID, Cause: "REPAIR_SOURCE_UNAVAILABLE"})
					continue
				}
				item.BaseRevision = source.BaseRevision
			}
		case "READ_ONLY_SNAPSHOT":
			revision, producer, generation, err := freshReviewArtifactRevision(tx, item.TaskID, stage)
			var integration *repairIntegrationRequired
			if errors.As(err, &integration) {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "REPAIR_INTEGRATION_REQUIRED",
					RepairTaskID: integration.taskID, IntegrationTargetRef: integration.targetRef})
				continue
			}
			if errors.Is(err, errFreshReviewArtifactUnavailable) {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "ACCEPTED_ARTIFACT_REVISION_UNAVAILABLE"})
				continue
			}
			if err != nil {
				return FreshWork{}, err
			}
			item.BaseRevision = revision
			snapshot, err := readFreshWorkSnapshot(ctx, tx, grant, item.TaskID)
			if err != nil {
				return FreshWork{}, err
			}
			item.CaptureSnapshot = snapshot
			if revision != "" && (snapshot == nil || snapshot.State == "REMOVED") && grant.AllowWorkspaceCapture && grant.WorkspacePrepareRoot != "" {
				var sourceID string
				err := tx.QueryRowContext(ctx, `SELECT c.workspace_id FROM workspace_artifact_captures c JOIN workspaces w ON w.id=c.workspace_id
					JOIN committed_artifact_verifications v ON v.task_id=c.task_id
					JOIN evidence e ON e.id=v.evidence_id AND e.assignment_id=c.assignment_id AND e.generation=c.generation
					WHERE c.task_id=? AND c.generation=? AND w.project_id=? AND w.mission_id=? AND COALESCE(w.workstream_id,'')=?`,
					producer, generation, grant.ProjectID, grant.MissionID, item.WorkstreamID).Scan(&sourceID)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return FreshWork{}, err
				}
				if err == nil {
					source, capture, err := captureSnapshotSource(tx, grant, sourceID)
					if err == nil {
						if proof, err := resolveCaptureSnapshotSource(tx, source, capture, item.TaskID); err == nil && proof.Revision == revision {
							item.SourceWorkspaceID = source.ID
						}
					}
				}
			}
			if snapshot != nil {
				if revision != "" && revision != snapshot.Revision {
					block(FreshWorkBlock{TaskID: item.TaskID, Cause: "SNAPSHOT_ACCEPTANCE_REVISION_MISMATCH"})
					continue
				}
				context.SnapshotRevision = snapshot.Revision
				context.SnapshotCapture, err = readDirectiveSnapshotCapture(tx, snapshot.WorkspaceID, item.TaskID)
				if err != nil {
					return FreshWork{}, err
				}
			} else if revision == "" && preparedReviewers {
				var repair bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM native_task_repairs r WHERE r.task_id=? AND r.generation=? AND `+isReviewRepair+`)`,
					item.TaskID, item.Generation-1).Scan(&repair); err != nil {
					return FreshWork{}, err
				}
				if !repair {
					item.BaseRevision = grant.WorkspacePrepareBase
					context.SnapshotRevision = item.BaseRevision
					canUsePreparedWorkspace = true
				}
			}
		case "ARTIFACT_DIRECTORY":
			context.DeliverablePath = DirectoryDeliverableName
		}
		context.WorkspaceStrategy = item.WorkspaceStrategy
		context.Execution = &DirectiveExecutionContext{Version: 1, Mission: mission.Objective, PolicyVersion: mission.PolicyVersion,
			WorkstreamID: item.WorkstreamID, Workflow: item.Workflow, WorkflowVersion: item.WorkflowVersion, BaseRevision: item.BaseRevision}
		preparedIndex := -1
		if canUsePreparedWorkspace {
			for i, w := range prepared {
				if w.Strategy == item.WorkspaceStrategy && w.WorkstreamID == item.WorkstreamID && w.BaseRevision == item.BaseRevision {
					item.PreparedWorkspaceID = w.ID
					context.Execution.Workspace = w.Directory
					preparedIndex = i
					break
				}
			}
		}
		if snapshot := item.CaptureSnapshot; snapshot != nil {
			context.Execution.Workspace, context.Execution.BaseRevision = snapshot.directory, snapshot.Revision
		}
		if capacity := result.WorkspaceReservationCapacity; canUsePreparedWorkspace && preparedIndex < 0 && capacity != nil && capacity.Remaining == 0 {
			block(FreshWorkBlock{TaskID: item.TaskID, Cause: "WORKSPACE_RESERVATION_CAPACITY_EXHAUSTED"})
			continue
		}
		if _, err := encodeFreshExecutionManifest(freshExecutionManifest{TaskID: item.TaskID, TaskVersion: item.ExpectedVersion,
			Generation: item.Generation, Context: context}); err != nil {
			if errors.Is(err, errFreshContextTooLarge) {
				block(FreshWorkBlock{TaskID: item.TaskID, Cause: "CONTEXT_TOO_LARGE"})
				continue
			}
			return FreshWork{}, err
		}
		result.Tasks = append(result.Tasks, item.FreshWorkItem)
		if preparedIndex >= 0 {
			prepared = slices.Delete(prepared, preparedIndex, preparedIndex+1)
		}
	}
	if len(result.Tasks) > 0 {
		result.State = "READY"
	} else if result.Truncated {
		result.State = "UNCONFIRMED"
	} else if len(result.Blocked) > 0 {
		result.State = "BLOCKED"
	} else if unresolved && writers {
		result.State = "PROVISION_RECONCILIATION_REQUIRED"
	}
	return result, nil
}

// Suggest unused coordinator workspaces in the current pool. Launch rechecks physical custody and eligibility.
func readPreparedFreshWorkspaces(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, writers, reviewers bool) ([]Workspace, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+workspaceColumns+` FROM workspaces
		WHERE project_id=?1 AND mission_id=?2 AND state='READY'
		AND ((strategy='GIT_WORKTREE' AND ?3 AND base_revision=?4 AND admin_id=id)
			OR (strategy='ARTIFACT_DIRECTORY' AND ?5 AND base_revision='' AND admin_id<>'')
			OR (strategy='READ_ONLY_SNAPSHOT' AND ?6 AND base_revision=?4 AND admin_id<>''
				AND NOT EXISTS(SELECT 1 FROM coordinator_capture_snapshot_requests s WHERE s.workspace_id=workspaces.id)
				AND NOT EXISTS(SELECT 1 FROM workspace_native_reviewers r WHERE r.workspace_id=workspaces.id)))
		AND EXISTS(SELECT 1 FROM coordinator_worktree_requests r WHERE r.workspace_id=workspaces.id
			AND r.project_id=workspaces.project_id AND r.mission_id=workspaces.mission_id)
		AND NOT EXISTS(SELECT 1 FROM workspace_native_writers ww WHERE ww.workspace_id=workspaces.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_candidates c WHERE c.workspace_id=workspaces.id)
		AND NOT EXISTS(SELECT 1 FROM workspace_retention_pins pin WHERE pin.workspace_id=workspaces.id)
		ORDER BY created_at,id LIMIT ?7`, grant.ProjectID, grant.MissionID, writers && grant.AllowWorkspaceCapture, grant.WorkspacePrepareBase,
		writers && grant.AllowArtifactWorkspace, reviewers, instanceConcurrencyLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var prepared []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		if w.Directory == filepath.Join(grant.WorkspacePrepareRoot, w.ID) {
			prepared = append(prepared, w)
		}
	}
	return prepared, rows.Err()
}

func readFreshWorkSnapshot(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, task string) (*FreshWorkSnapshot, error) {
	var slot FreshWorkSnapshot
	var requestID, repository, workstream string
	err := tx.QueryRowContext(ctx, `SELECT r.workspace_id,r.source_workspace_id,w.base_revision,w.state,w.directory,w.repository,COALESCE(w.workstream_id,''),
		CASE WHEN length(CAST(r.request_id AS BLOB)) BETWEEN 1 AND 256 THEN r.request_id ELSE '' END
		FROM coordinator_capture_snapshot_requests r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.project_id=? AND r.mission_id=? AND r.review_task_id=? AND w.project_id=r.project_id AND w.mission_id=r.mission_id
		AND w.strategy='READ_ONLY_SNAPSHOT'
		ORDER BY (w.state='REMOVED'),r.workspace_id LIMIT 1`, grant.ProjectID, grant.MissionID, task).
		Scan(&slot.WorkspaceID, &slot.SourceWorkspaceID, &slot.Revision, &slot.State, &slot.directory, &repository, &workstream, &requestID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if grant.WorkspacePrepareRoot == "" || slot.directory != filepath.Join(grant.WorkspacePrepareRoot, slot.WorkspaceID) {
		slot.State = "POOL_UNCONFIRMED"
	} else if slot.State == "READY" || slot.State == "RESERVED" || slot.State == "PROVISIONING" {
		capture, err := readDirectiveSnapshotCapture(tx, slot.WorkspaceID, task)
		if err != nil {
			return nil, err
		}
		if capture == nil || capture.SourceWorkspaceID != slot.SourceWorkspaceID || !reviewRevisionPattern.MatchString(slot.Revision) {
			slot.State = "CAPTURE_UNCONFIRMED"
		} else if slot.State != "READY" && validateCoordinatorIdentifier("request", requestID) == nil {
			source, preserved, err := captureSnapshotSource(tx, grant, slot.SourceWorkspaceID)
			if err == nil && source.Repository == repository && source.WorkstreamID == workstream {
				snapshot := Workspace{ID: slot.WorkspaceID, BaseRevision: slot.Revision}
				if _, err := readBoundCaptureSnapshotSource(tx, snapshot, source, preserved, task); err == nil {
					slot.PrepareRequestID = requestID
				}
			}
		}
	}
	return &slot, nil
}
