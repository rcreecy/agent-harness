package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"time"
)

type NativeAssignmentInventoryItem struct {
	TaskID                string             `json:"task_id"`
	WorkstreamID          string             `json:"workstream_id,omitempty"`
	AssignmentID          string             `json:"assignment_id"`
	Generation            int                `json:"generation"`
	TaskState             string             `json:"task_state"`
	AssignmentState       string             `json:"assignment_state"`
	AssignedAt            string             `json:"assigned_at,omitempty"`
	DeliveryState         string             `json:"delivery_state"`
	ReservationID         string             `json:"reservation_id"`
	Role                  string             `json:"role"`
	WorkspaceID           string             `json:"workspace_id,omitempty"`
	CurrentGrant          bool               `json:"current_grant"`
	Enrollment            string             `json:"enrollment"`
	FreshExecution        bool               `json:"fresh_execution,omitempty"`
	StartedTurnID         string             `json:"started_turn_id,omitempty"`
	SettledTurnID         string             `json:"settled_turn_id,omitempty"`
	Profile               AgentDefinitionRef `json:"profile,omitzero"`
	ProfileStatus         string             `json:"profile_status,omitempty"`
	ExecutionSlot         string             `json:"execution_slot,omitempty"`
	PriorNativeSession    string             `json:"-"`
	PriorWorkspaceVersion int                `json:"-"`

	StartReceiptUnconfirmed bool `json:"start_receipt_unconfirmed,omitempty"`
	ArchiveRequired         bool `json:"archive_required,omitempty"`
	ArtifactHandoffMissing  bool `json:"artifact_handoff_missing,omitempty"`
}

const freshWriterNeedsArchive = `a.state='RELEASED' AND (t.state='ACCEPTED' OR ` + supersededCaptureWriterProof + `)
	AND ww.reservation_id IS NOT NULL AND w.state='READY' AND s.status='ENROLLED'
	AND f.started_turn_id<>'' AND f.started_turn_id=f.settled_turn_id`

const freshAccessRetryNeedsArchive = `a.state='QUARANTINED' AND sr.archived=0 AND s.status='RETIRED'
 AND w.state='READY' AND sr.socket_path=?7 AND ?10<>'' AND sr.profile_path=?10
 AND f.started_turn_id<>'' AND f.started_turn_id=f.settled_turn_id
 AND EXISTS(SELECT 1 FROM native_task_repairs r WHERE r.assignment_id=a.id AND r.task_id=t.id AND r.generation=a.generation
  AND json_extract(r.response,'$.snapshot_id')=w.id AND ` + isReviewRepair + `)`

const freshAssignmentNeedsArchive = `(` + freshAcceptedReviewerNeedsArchive + ` OR (` + freshWriterNeedsArchive + `) OR (` + freshAccessRetryNeedsArchive + `))`

// CoordinatorNativeAssignmentInventory returns recorded, generation-bound
// ownership independently of any runtime observation.
func (s *Store) CoordinatorNativeAssignmentInventory(ctx context.Context, grant CoordinatorGrant) ([]NativeAssignmentInventoryItem, bool, error) {
	if grant.NativeSocket == "" || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return nil, false, errors.New("native assignment inventory requires a mission runtime grant")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, false, err
	}
	var artifactPoolPrefix string
	if grant.AllowArtifactWorkspace && grant.WorkspacePrepareRoot != "" {
		artifactPoolPrefix = grant.WorkspacePrepareRoot + string(filepath.Separator)
	}
	rows, err := tx.QueryContext(ctx, nativeDirectiveBindings+`
		SELECT t.id,COALESCE(tw.workstream_id,''),a.id,a.generation,t.state,a.state,
		CASE WHEN length(CAST(a.created_at AS BLOB)) BETWEEN 20 AND 40 THEN a.created_at ELSE '' END,
		CASE WHEN count(d.id)=1 THEN min(d.state) ELSE 'UNKNOWN' END,p.id,p.role,COALESCE(w.id,''),
		p.grant_version=?3 AND p.coordinator_session_id=?4,
		CASE WHEN s.status IN ('ENROLLED','PROVISIONAL','RETIRED') THEN s.status ELSE 'MISMATCH' END,
		CASE WHEN p.grant_version<?3 AND s.status='ENROLLED' AND w.state='READY' AND (
			(?6 AND p.role='implementation' AND wr.socket_path=?7 AND wr.profile_path=?8
				AND wr.provision_grant_version<=p.grant_version AND (w.strategy='GIT_WORKTREE' OR
					(w.strategy='ARTIFACT_DIRECTORY' AND f.reservation_id IS NOT NULL AND ?9<>'' AND w.directory=?9||w.id)))
			OR (p.role='reviewer' AND w.strategy='READ_ONLY_SNAPSHOT' AND sr.archived=0 AND f.reservation_id IS NOT NULL
				AND sr.socket_path=?7 AND ?10<>'' AND sr.profile_path=?10)
		) THEN p.native_session_id ELSE '' END,
		COALESCE(w.version,0),f.reservation_id IS NOT NULL,COALESCE(f.started_turn_id,''),COALESCE(f.settled_turn_id,''),
		f.start_directive_digest IS NOT NULL AND f.started_turn_id IS NULL AND count(d.id)=1
			AND min(d.state) IN ('PENDING','UNKNOWN'),
		COALESCE(`+freshAssignmentNeedsArchive+`,0),
		count(d.id)=1 AND COALESCE(max(CASE WHEN `+unhandedArtifactTurnBinding+`
			AND a.state IN ('CLAIMED','ACTIVE') AND d.state IN ('SUBMITTED_UNKNOWN','DELIVERED') THEN 1 ELSE 0 END),0),
		CASE WHEN length(CAST(f.manifest AS BLOB)) BETWEEN 1 AND ?11 THEN f.manifest ELSE '' END,
		CASE WHEN length(f.digest)=71 THEN f.digest ELSE '' END
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		JOIN assignments a ON a.task_id=t.id AND a.generation=t.generation
		JOIN native_worker_provisions p ON p.native_session_id=a.session_id AND p.project_id=m.project_id AND p.mission_id=m.id
		LEFT JOIN sessions s ON s.id=a.session_id AND s.project_id=p.project_id AND s.role=p.role AND s.role=t.required_role
		LEFT JOIN task_workstreams tw ON tw.task_id=t.id AND tw.mission_id=m.id
		LEFT JOIN workspace_native_writers ww ON ww.reservation_id=p.id
		LEFT JOIN workspace_writer_runtime_routes wr ON wr.reservation_id=ww.reservation_id
		LEFT JOIN workspace_native_reviewers sr ON sr.reservation_id=p.id
		LEFT JOIN workspaces w ON w.id=COALESCE(ww.workspace_id,sr.workspace_id) AND w.project_id=p.project_id AND w.mission_id=p.mission_id
		LEFT JOIN directive_bindings d ON d.assignment_id=a.id AND d.project_id=m.project_id AND d.mission_id=m.id
		LEFT JOIN directives receipt ON receipt.id=d.id
		LEFT JOIN fresh_writer_contexts f ON f.reservation_id=p.id AND f.generation=a.generation
		WHERE m.project_id=?1 AND m.id=?2 AND p.state='OBSERVED'
		AND (a.state IN ('CLAIMED','ACTIVE','HANDOFF') OR `+freshAssignmentNeedsArchive+`)
		AND (ww.reservation_id IS NULL OR (ww.assignment_id=a.id AND ww.task_id=t.id AND w.id IS NOT NULL))
		AND (sr.reservation_id IS NULL OR (sr.assignment_id=a.id AND sr.task_id=t.id AND w.id IS NOT NULL))
		GROUP BY a.id ORDER BY COALESCE((`+freshWriterNeedsArchive+`),0),f.settled_turn_id IS NOT NULL,a.id LIMIT ?5`,
		grant.ProjectID, grant.MissionID, grant.Version, grant.SessionID, instanceConcurrencyLimit+1,
		grant.WorkspaceWriters && grant.WritableCodexProfile != "", grant.NativeSocket, grant.WritableCodexProfile,
		artifactPoolPrefix, grant.SnapshotReviewerProfile, maxFreshExecutionManifestBytes)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]NativeAssignmentInventoryItem, 0, instanceConcurrencyLimit)
	for rows.Next() {
		if len(items) == instanceConcurrencyLimit {
			return items, true, nil
		}
		var item NativeAssignmentInventoryItem
		var manifestBody, manifestDigest string
		if err := rows.Scan(&item.TaskID, &item.WorkstreamID, &item.AssignmentID, &item.Generation, &item.TaskState,
			&item.AssignmentState, &item.AssignedAt, &item.DeliveryState, &item.ReservationID, &item.Role, &item.WorkspaceID, &item.CurrentGrant, &item.Enrollment,
			&item.PriorNativeSession, &item.PriorWorkspaceVersion, &item.FreshExecution, &item.StartedTurnID, &item.SettledTurnID,
			&item.StartReceiptUnconfirmed, &item.ArchiveRequired, &item.ArtifactHandoffMissing, &manifestBody, &manifestDigest); err != nil {
			return nil, false, err
		}
		if _, err := time.Parse(time.RFC3339Nano, item.AssignedAt); err != nil {
			item.AssignedAt = ""
		}
		if item.FreshExecution {
			item.ProfileStatus = "UNCONFIRMED"
			manifest, err := decodeFreshExecutionManifest(manifestBody, manifestDigest)
			if err == nil && manifest.TaskID == item.TaskID && manifest.Generation == item.Generation {
				pin := manifest.Context.AgentDefinition
				if pin.Role == item.Role && pin.Version > 0 && workflowKey.MatchString(pin.Name) {
					item.Profile, item.ProfileStatus = pin.AgentDefinitionRef, "PINNED"
				}
			}
			switch {
			case item.SettledTurnID == "":
				item.ExecutionSlot = "HELD"
			case item.SettledTurnID == item.StartedTurnID:
				item.ExecutionSlot = "RELEASED"
			default:
				item.ExecutionSlot = "UNCONFIRMED"
			}
		}
		items = append(items, item)
	}
	return items, false, rows.Err()
}
