package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"
	"unicode/utf8"

	"agent-harness/internal/core"
)

const projectSnapshotLimit = 10
const projectSnapshotObjectiveChars = 500
const projectSnapshotFieldBytes = 256
const projectSnapshotMaxBytes = 96 << 10
const projectSnapshotPageBytes = 18 << 10

// ProjectSnapshot reports persisted orchestration state in a single project.
// Session status describes registration, and dispatch mode describes the local
// database fence. Neither field establishes native activity or authority.
type ProjectSnapshot struct {
	ProjectID          string                                  `json:"project_id"`
	DispatchMode       string                                  `json:"dispatch_mode,omitempty"`
	DetailsOmitted     bool                                    `json:"details_omitted,omitempty"`
	TaskStates         map[string]int                          `json:"task_states"`
	AssignmentCapacity map[string]int                          `json:"assignment_capacity,omitempty"`
	CapacityStatus     string                                  `json:"capacity_status"`
	NativeDelivery     snapshotDelivery                        `json:"native_delivery"`
	HookObservation    snapshotHookObservation                 `json:"hook_observation"`
	Missions           projectSnapshotPage[missionSnapshot]    `json:"missions"`
	Tasks              projectSnapshotPage[taskSnapshot]       `json:"tasks"`
	Assignments        projectSnapshotPage[assignmentSnapshot] `json:"assignments"`
	Sessions           projectSnapshotPage[sessionSnapshot]    `json:"sessions"`
	Events             projectSnapshotPage[taskEventSnapshot]  `json:"events"`
}

type projectSnapshotPage[T any] struct {
	Items     []T  `json:"items"`
	Truncated bool `json:"truncated"`
}

type missionSnapshot struct {
	ID                 string `json:"mission_id,omitempty"`
	Objective          string `json:"objective"`
	ObjectiveTruncated bool   `json:"objective_truncated"`
	Status             string `json:"status,omitempty"`
	Version            int    `json:"version"`
	DetailsOmitted     bool   `json:"details_omitted,omitempty"`
}

type taskSnapshot struct {
	ID                 string           `json:"task_id,omitempty"`
	MissionID          string           `json:"mission_id,omitempty"`
	WorkstreamID       string           `json:"workstream_id,omitempty"`
	Objective          string           `json:"objective"`
	ObjectiveTruncated bool             `json:"objective_truncated"`
	State              string           `json:"state,omitempty"`
	Version            int              `json:"version"`
	Generation         int              `json:"generation"`
	Priority           int              `json:"priority"`
	RequiredGate       string           `json:"required_gate,omitempty"`
	RequiredRole       string           `json:"required_role,omitempty"`
	NativeRequired     bool             `json:"native_required,omitempty"`
	DetailsOmitted     bool             `json:"details_omitted,omitempty"`
	Blocker            *blockerSnapshot `json:"blocker,omitempty"`
	Acceptance         *taskAcceptance  `json:"acceptance,omitempty"`
}

type assignmentSnapshot struct {
	ID             string `json:"assignment_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	SessionID      string `json:"session_id,omitempty"`
	Generation     int    `json:"generation"`
	State          string `json:"state,omitempty"`
	DetailsOmitted bool   `json:"details_omitted,omitempty"`
}

type sessionSnapshot struct {
	ID             string `json:"session_id,omitempty"`
	Role           string `json:"role,omitempty"`
	Status         string `json:"registration_status,omitempty"`
	DetailsOmitted bool   `json:"details_omitted,omitempty"`
}

type taskEventSnapshot struct {
	ID             string `json:"event_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	AssignmentID   string `json:"assignment_id,omitempty"`
	Generation     int    `json:"generation,omitempty"`
	Kind           string `json:"kind,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	DetailsOmitted bool   `json:"details_omitted,omitempty"`
}

type snapshotDelivery struct {
	Status string         `json:"status"`
	States map[string]int `json:"states"`
}

type snapshotHookObservation struct {
	Coverage    string `json:"coverage"`
	EventName   string `json:"event_name,omitempty"`
	RecordedAt  string `json:"recorded_at,omitempty"`
	Unsupported bool   `json:"unsupported,omitempty"`
}

type blockerSnapshot struct {
	Cause            string `json:"cause,omitempty"`
	UnblockCondition string `json:"unblock_condition,omitempty"`
	DetailsOmitted   bool   `json:"details_omitted,omitempty"`
}

func (b *blockerSnapshot) validateText() {
	if validateBlockerText("cause", b.Cause, taskBlockerCauseBytes) != nil {
		b.Cause, b.DetailsOmitted = "", true
	}
	if validateBlockerText("unblock condition", b.UnblockCondition, taskBlockerConditionBytes) != nil {
		b.UnblockCondition, b.DetailsOmitted = "", true
	}
}

// RedactSessionBindings removes the identifiers used by cooperative mutation
// tools before returning the snapshot on a shared MCP connection.
func (p *ProjectSnapshot) RedactSessionBindings() {
	for i := range p.Assignments.Items {
		p.Assignments.Items[i].ID = ""
		p.Assignments.Items[i].SessionID = ""
	}
	for i := range p.Sessions.Items {
		p.Sessions.Items[i].ID = ""
	}
	for i := range p.Events.Items {
		p.Events.Items[i].AssignmentID = ""
	}
}

func (s *Store) ProjectSnapshot(projectID string) (ProjectSnapshot, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return ProjectSnapshot{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ProjectSnapshot{}, err
	}
	defer tx.Rollback()
	view := ProjectSnapshot{ProjectID: projectID}
	// Reading one extra byte distinguishes an oversized value without loading
	// a full legacy field or returning a partial identifier to a client.
	fieldProbeBytes := projectSnapshotFieldBytes + 1
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(substr(CAST(value AS BLOB),1,?),'') FROM runtime_state WHERE key='dispatch_mode'`, fieldProbeBytes).Scan(&view.DispatchMode); err != nil {
		return ProjectSnapshot{}, err
	}
	counts, stateDetailsOmitted, err := snapshotTaskStates(ctx, tx, projectID, "")
	if err != nil {
		return ProjectSnapshot{}, err
	}
	view.TaskStates = counts
	view.DetailsOmitted = omitLongSnapshotFields(&view.DispatchMode) || stateDetailsOmitted
	view.HookObservation = snapshotHookObservation{Coverage: "UNKNOWN"}
	observation, err := latestProjectObservation(tx, projectID)
	if err == nil {
		coverage, _ := observation["coverage"].(string)
		event, _ := observation["event_name"].(string)
		at, _ := observation["created_at"].(string)
		unsupported, _ := observation["unsupported"].(bool)
		if !omitLongSnapshotFields(&coverage, &event, &at) && coverage != "" {
			view.HookObservation = snapshotHookObservation{Coverage: coverage, EventName: event, RecordedAt: at, Unsupported: unsupported}
		}
	}
	view.NativeDelivery, err = projectSnapshotDelivery(ctx, tx, projectID)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	view.CapacityStatus = "UNKNOWN"
	if policy, policyErr := readProjectConcurrency(tx, projectID); policyErr == nil {
		if active, limit, capacityErr := assignmentCapacity(tx, projectID); capacityErr == nil {
			view.AssignmentCapacity = policy.values()
			view.AssignmentCapacity["live_assignments"] = active
			view.AssignmentCapacity["effective_limit"] = limit
			view.CapacityStatus = "LOCAL_STATE"
		}
	}
	// RFC3339Nano omits trailing fractional zeros. Remove the UTC suffix so
	// an exact or shorter fractional instant sorts before a later fraction.
	view.Missions, err = readSnapshotPage(ctx, tx, `
		SELECT COALESCE(substr(CAST(id AS BLOB),1,?2),''),substr(objective,1,?3),length(objective)>?3,
			COALESCE(substr(CAST(status AS BLOB),1,?2),''),version
		FROM missions WHERE project_id=?1 ORDER BY rtrim(created_at,'Z') DESC,id DESC LIMIT ?4`,
		func(rows *sql.Rows, item *missionSnapshot) error {
			err := rows.Scan(&item.ID, &item.Objective, &item.ObjectiveTruncated, &item.Status, &item.Version)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.Status)
			return err
		}, projectID, fieldProbeBytes, projectSnapshotObjectiveChars, projectSnapshotLimit+1)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	view.Tasks, err = readSnapshotPage(ctx, tx, `
		SELECT COALESCE(substr(CAST(t.id AS BLOB),1,?2),''),COALESCE(substr(CAST(t.mission_id AS BLOB),1,?2),''),
			substr(t.objective,1,?3),length(t.objective)>?3,COALESCE(substr(CAST(t.state AS BLOB),1,?2),''),t.version,t.generation,t.priority,
			COALESCE(substr(CAST(t.required_gate AS BLOB),1,?2),''),COALESCE(substr(CAST(t.required_role AS BLOB),1,?2),''),
			COALESCE(substr(CAST(tw.workstream_id AS BLOB),1,?2),''),t.native_required,
			COALESCE(substr(CAST(b.cause AS BLOB),1,?2),''),COALESCE(substr(CAST(b.unblock_condition AS BLOB),1,?2),'')
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		LEFT JOIN task_workstreams tw ON tw.task_id=t.id AND tw.mission_id=m.id
		LEFT JOIN task_blockers b ON `+currentTaskBlocker+`
		WHERE m.project_id=?1 ORDER BY rtrim(t.created_at,'Z') DESC,t.id DESC LIMIT ?4`,
		func(rows *sql.Rows, item *taskSnapshot) error {
			var blocker blockerSnapshot
			err := rows.Scan(&item.ID, &item.MissionID, &item.Objective, &item.ObjectiveTruncated, &item.State, &item.Version, &item.Generation, &item.Priority, &item.RequiredGate, &item.RequiredRole, &item.WorkstreamID, &item.NativeRequired, &blocker.Cause, &blocker.UnblockCondition)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.MissionID, &item.State, &item.RequiredGate, &item.RequiredRole, &item.WorkstreamID)
			if blocker.Cause != "" || blocker.UnblockCondition != "" {
				blocker.DetailsOmitted = omitLongSnapshotFields(&blocker.Cause, &blocker.UnblockCondition)
				item.Blocker = &blocker
			}
			return err
		}, projectID, fieldProbeBytes, projectSnapshotObjectiveChars, projectSnapshotLimit+1)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	view.Assignments, err = readSnapshotPage(ctx, tx, `
		SELECT COALESCE(substr(CAST(a.id AS BLOB),1,?2),''),COALESCE(substr(CAST(a.task_id AS BLOB),1,?2),''),
			COALESCE(substr(CAST(s.id AS BLOB),1,?2),''),a.generation,a.state
		FROM assignments a JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		JOIN missions m ON m.id=t.mission_id LEFT JOIN sessions s ON s.id=a.session_id AND s.project_id=m.project_id
		WHERE m.project_id=?1 AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')
		ORDER BY rtrim(a.created_at,'Z') DESC,a.id DESC LIMIT ?3`,
		func(rows *sql.Rows, item *assignmentSnapshot) error {
			err := rows.Scan(&item.ID, &item.TaskID, &item.SessionID, &item.Generation, &item.State)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.TaskID, &item.SessionID, &item.State)
			return err
		}, projectID, fieldProbeBytes, projectSnapshotLimit+1)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	view.Sessions, err = readSnapshotPage(ctx, tx, `
		SELECT COALESCE(substr(CAST(id AS BLOB),1,?2),''),COALESCE(substr(CAST(role AS BLOB),1,?2),''),
			COALESCE(substr(CAST(status AS BLOB),1,?2),'')
		FROM sessions WHERE project_id=?1 ORDER BY rtrim(created_at,'Z') DESC,id DESC LIMIT ?3`,
		func(rows *sql.Rows, item *sessionSnapshot) error {
			err := rows.Scan(&item.ID, &item.Role, &item.Status)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.Role, &item.Status)
			return err
		}, projectID, fieldProbeBytes, projectSnapshotLimit+1)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	view.Events, err = readSnapshotPage(ctx, tx, `
		SELECT COALESCE(substr(CAST(e.id AS BLOB),1,?2),''),COALESCE(substr(CAST(e.task_id AS BLOB),1,?2),''),
			COALESCE(substr(CAST(e.assignment_id AS BLOB),1,?2),''),COALESCE(e.generation,0),
			COALESCE(substr(CAST(e.kind AS BLOB),1,?2),''),COALESCE(substr(CAST(e.created_at AS BLOB),1,?2),'')
		FROM events e JOIN tasks t ON t.id=e.task_id JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=?1 ORDER BY rtrim(e.created_at,'Z') DESC,e.id DESC LIMIT ?3`,
		func(rows *sql.Rows, item *taskEventSnapshot) error {
			err := rows.Scan(&item.ID, &item.TaskID, &item.AssignmentID, &item.Generation, &item.Kind, &item.CreatedAt)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.TaskID, &item.AssignmentID, &item.Kind, &item.CreatedAt)
			return err
		}, projectID, fieldProbeBytes, projectSnapshotLimit+1)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	taskPageBytes := 2
	for i := range view.Tasks.Items {
		item := &view.Tasks.Items[i]
		if item.State == "ACCEPTED" && item.ID != "" {
			acceptance, err := readTaskAcceptance(tx, item.ID, item.Generation, item.RequiredGate)
			if err != nil {
				return ProjectSnapshot{}, err
			}
			item.Acceptance = &acceptance
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return ProjectSnapshot{}, err
		}
		taskPageBytes += len(encoded) + 1
		if taskPageBytes > projectSnapshotPageBytes {
			view.Tasks.Items = view.Tasks.Items[:i]
			view.Tasks.Truncated = true
			break
		}
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return ProjectSnapshot{}, err
	}
	if len(encoded) > projectSnapshotMaxBytes {
		return ProjectSnapshot{}, errors.New("stored project snapshot exceeds the response limit")
	}
	return view, nil
}

func omitLongSnapshotFields(fields ...*string) bool {
	omitted := false
	for _, field := range fields {
		if len(*field) > projectSnapshotFieldBytes || !utf8.ValidString(*field) {
			*field = ""
			omitted = true
		}
	}
	return omitted
}

func readSnapshotPage[T any](ctx context.Context, tx *sql.Tx, query string, scan func(*sql.Rows, *T) error, args ...any) (projectSnapshotPage[T], error) {
	page := projectSnapshotPage[T]{Items: make([]T, 0, projectSnapshotLimit)}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	pageBytes := 2
	for rows.Next() {
		if len(page.Items) == projectSnapshotLimit {
			page.Truncated = true
			break
		}
		var item T
		if err := scan(rows, &item); err != nil {
			return page, err
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return page, err
		}
		pageBytes += len(encoded) + 1
		if pageBytes > projectSnapshotPageBytes {
			page.Truncated = true
			break
		}
		page.Items = append(page.Items, item)
	}
	return page, rows.Err()
}

func snapshotTaskStates(ctx context.Context, tx *sql.Tx, projectID, missionID string) (map[string]int, bool, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT CASE WHEN t.state IN ('PENDING','READY','ASSIGNED','RUNNING','VERIFYING','ACCEPTED','BLOCKED',
			'WAITING','ESCALATED','CANCELLED','SUPERSEDED') THEN t.state ELSE 'UNKNOWN' END AS bounded_state, count(*)
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=?1 AND (?2='' OR m.id=?2) GROUP BY bounded_state`, projectID, missionID)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	counts := map[string]int{}
	omitted := false
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return nil, false, err
		}
		omitted = omitted || state == "UNKNOWN"
		counts[state] = count
	}
	return counts, omitted, rows.Err()
}

type missionAcceptedTask struct {
	admittedAt              string
	ID                      string         `json:"task_id,omitempty"`
	Objective               string         `json:"objective"`
	ObjectiveTruncated      bool           `json:"objective_truncated"`
	Version                 int            `json:"version"`
	Generation              int            `json:"generation"`
	RequiredGate            string         `json:"required_gate,omitempty"`
	WorkstreamID            string         `json:"workstream_id,omitempty"`
	Acceptance              taskAcceptance `json:"acceptance"`
	AdmissionToAcceptanceMs *int64         `json:"admission_to_acceptance_ms,omitempty"`
	DirectoryWorkspaceID    string         `json:"directory_workspace_id,omitempty"`
	DetailsOmitted          bool           `json:"details_omitted,omitempty"`
}

type missionFinding struct {
	ID             string `json:"finding_id,omitempty"`
	TaskID         string `json:"task_id,omitempty"`
	Revision       string `json:"source_revision,omitempty"`
	Impact         string `json:"impact"`
	Invariant      string `json:"invariant,omitempty"`
	DetailsOmitted bool   `json:"details_omitted,omitempty"`
}

type missionTaskBlocker struct {
	DisplayObjective string `json:"-"`
	TaskID           string `json:"task_id,omitempty"`
	WorkstreamID     string `json:"workstream_id,omitempty"`
	TaskVersion      int    `json:"task_version"`
	blockerSnapshot
}

type MissionProgress struct {
	TaskBlockers         projectSnapshotPage[missionTaskBlocker]  `json:"task_blockers"`
	TaskStates           map[string]int                           `json:"task_states"`
	AcceptedTasks        projectSnapshotPage[missionAcceptedTask] `json:"accepted_tasks"`
	BlockingFindingCount int                                      `json:"blocking_finding_count"`
	BlockingFindings     projectSnapshotPage[missionFinding]      `json:"blocking_findings"`
	CompletionState      string                                   `json:"completion_state"`
	CompletionBlockers   map[string]int                           `json:"completion_blockers,omitempty"`
	NativeExecution      MissionNativeExecution                   `json:"native_execution"`
}

type MissionNativeExecution struct {
	ProvisionAttempts      int `json:"provision_attempts"`
	FreshProvisionAttempts int `json:"fresh_provision_attempts"`
	FreshStartIntents      int `json:"fresh_start_intents"`
	FreshStartReceipts     int `json:"fresh_start_receipts"`
}

// CoordinatorMissionProgress reads the granted mission independently of its
// native runtime, including accepted tasks whose workspaces were retired.
func (s *Store) CoordinatorMissionProgress(grant CoordinatorGrant) (MissionProgress, error) {
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return MissionProgress{}, errors.New("mission progress requires a mission management grant")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return MissionProgress{}, err
	}
	defer tx.Rollback()
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return MissionProgress{}, err
	}
	return readMissionProgress(ctx, tx, grant.ProjectID, grant.MissionID, mission.status, grant.AllowArtifactWorkspace, grant.WorkspacePrepareRoot)
}

func readMissionProgress(ctx context.Context, tx *sql.Tx, project, missionID, status string, allowArtifactWorkspace bool, workspacePrepareRoot string) (MissionProgress, error) {
	var err error
	var view MissionProgress
	view.TaskStates, _, err = snapshotTaskStates(ctx, tx, project, missionID)
	if err != nil {
		return MissionProgress{}, err
	}
	view.TaskBlockers, err = readSnapshotPage(ctx, tx, `SELECT substr(CAST(t.id AS BLOB),1,?3),
		COALESCE(substr(CAST(tw.workstream_id AS BLOB),1,?3),''),t.version,substr(t.objective,1,160),
		substr(CAST(b.cause AS BLOB),1,?4),substr(CAST(b.unblock_condition AS BLOB),1,?5)
		FROM task_blockers b JOIN tasks t ON `+currentTaskBlocker+`
		JOIN missions m ON m.id=t.mission_id
		LEFT JOIN task_workstreams tw ON tw.task_id=t.id AND tw.mission_id=m.id
		WHERE m.project_id=?1 AND m.id=?2
		ORDER BY t.priority DESC,rtrim(b.opened_at,'Z') DESC,t.id LIMIT ?6`,
		func(rows *sql.Rows, item *missionTaskBlocker) error {
			err := rows.Scan(&item.TaskID, &item.WorkstreamID, &item.TaskVersion, &item.DisplayObjective, &item.Cause, &item.UnblockCondition)
			item.DetailsOmitted = omitLongSnapshotFields(&item.TaskID, &item.WorkstreamID)
			item.blockerSnapshot.validateText()
			return err
		}, project, missionID, projectSnapshotFieldBytes+1, taskBlockerCauseBytes+1, taskBlockerConditionBytes+1, projectSnapshotLimit+1)
	if err != nil {
		return MissionProgress{}, err
	}
	// Count each durable reservation once, with no grant-version filter.
	// Adoption changes authority on the same row. A receipt is evidence of
	// native acknowledgement, independent of execution or model usage.
	counts := &view.NativeExecution
	if err := tx.QueryRowContext(ctx, nativeDirectiveBindings+`
		SELECT count(*),count(f.reservation_id),count(f.start_directive_digest),
		count(CASE WHEN f.started_turn_id<>''
			AND json_extract(receipt.payload,'$.receipt_kind')='native_turn'
			AND json_extract(receipt.payload,'$.queued_message_id')=f.started_turn_id THEN 1 END)
		FROM native_worker_provisions p
		LEFT JOIN fresh_writer_contexts f ON f.reservation_id=p.id
		LEFT JOIN directive_bindings d ON d.id=f.outbox_id AND d.project_id=p.project_id AND d.mission_id=p.mission_id
			AND d.generation=f.generation
		LEFT JOIN assignments a ON a.id=d.assignment_id AND a.session_id=p.native_session_id
		LEFT JOIN directives receipt ON receipt.id=d.id AND a.id IS NOT NULL
		WHERE p.project_id=? AND p.mission_id=?`, project, missionID).
		Scan(&counts.ProvisionAttempts, &counts.FreshProvisionAttempts, &counts.FreshStartIntents, &counts.FreshStartReceipts); err != nil {
		return MissionProgress{}, err
	}
	view.CompletionState, view.CompletionBlockers = missionCompletionReadback(tx, project, missionID, status, view.TaskStates)
	view.BlockingFindings, err = readSnapshotPage(ctx, tx, `SELECT substr(CAST(f.id AS BLOB),1,?3),
		COALESCE(substr(CAST(f.task_id AS BLOB),1,?3),''),substr(CAST(f.source_revision AS BLOB),1,?3),f.impact,
		substr(CAST(f.invariant AS BLOB),1,?3),count(*) OVER () FROM findings f WHERE `+missionBlockingFindings+
		` ORDER BY f.impact,rtrim(f.created_at,'Z') DESC,f.id DESC LIMIT ?4`,
		func(rows *sql.Rows, item *missionFinding) error {
			err := rows.Scan(&item.ID, &item.TaskID, &item.Revision, &item.Impact, &item.Invariant, &view.BlockingFindingCount)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.TaskID, &item.Revision, &item.Invariant)
			return err
		}, project, missionID, projectSnapshotFieldBytes+1, projectSnapshotLimit+1)
	if err != nil {
		return MissionProgress{}, err
	}
	view.AcceptedTasks, err = readSnapshotPage(ctx, tx, `SELECT substr(CAST(t.id AS BLOB),1,?2),
		substr(t.objective,1,?3),length(t.objective)>?3,t.version,t.generation,substr(CAST(t.required_gate AS BLOB),1,?2),
		COALESCE(substr(CAST(tw.workstream_id AS BLOB),1,?2),''),
		CASE WHEN length(CAST(t.created_at AS BLOB))<=40 THEN t.created_at ELSE '' END
		FROM tasks t LEFT JOIN task_workstreams tw ON tw.task_id=t.id AND tw.mission_id=t.mission_id
		WHERE t.mission_id=?1 AND t.state='ACCEPTED'
		ORDER BY rtrim(t.created_at,'Z') DESC,t.id DESC LIMIT ?4`,
		func(rows *sql.Rows, item *missionAcceptedTask) error {
			err := rows.Scan(&item.ID, &item.Objective, &item.ObjectiveTruncated, &item.Version, &item.Generation,
				&item.RequiredGate, &item.WorkstreamID, &item.admittedAt)
			item.DetailsOmitted = omitLongSnapshotFields(&item.ID, &item.RequiredGate, &item.WorkstreamID)
			return err
		}, missionID, projectSnapshotFieldBytes+1, 160, projectSnapshotLimit+1)
	if err != nil {
		return MissionProgress{}, err
	}
	for i := range view.AcceptedTasks.Items {
		item := &view.AcceptedTasks.Items[i]
		acceptance, err := readTaskAcceptance(tx, item.ID, item.Generation, item.RequiredGate)
		if err != nil {
			return MissionProgress{}, err
		}
		item.Acceptance = acceptance
		if acceptance.Status == "RECORDED" {
			admitted, admissionErr := time.Parse(time.RFC3339Nano, item.admittedAt)
			accepted, acceptanceErr := time.Parse(time.RFC3339Nano, acceptance.AcceptedAt)
			elapsed := accepted.Sub(admitted)
			if admissionErr == nil && acceptanceErr == nil && elapsed >= 0 && admitted.Add(elapsed).Equal(accepted) {
				ms := elapsed.Milliseconds()
				item.AdmissionToAcceptanceMs = &ms
			}
		}
		if !allowArtifactWorkspace || acceptance.EvidenceID == "" {
			continue
		}
		err = tx.QueryRowContext(ctx, `SELECT substr(CAST(w.id AS BLOB),1,?6) FROM workspace_directory_deliverables d
			JOIN workspaces w ON w.id=d.workspace_id JOIN evidence e ON e.id=d.evidence_id
			JOIN workspace_native_writers ww ON ww.workspace_id=w.id AND ww.assignment_id=e.assignment_id AND ww.task_id=e.task_id
			WHERE d.evidence_id=?1 AND e.task_id=?2 AND w.project_id=?3 AND w.mission_id=?4
			AND w.strategy='ARTIFACT_DIRECTORY' AND w.directory=?5||w.id`,
			acceptance.EvidenceID, item.ID, project, missionID, workspacePrepareRoot+string(filepath.Separator), projectSnapshotFieldBytes+1).
			Scan(&item.DirectoryWorkspaceID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return MissionProgress{}, err
		}
		item.DetailsOmitted = omitLongSnapshotFields(&item.DirectoryWorkspaceID) || item.DetailsOmitted
	}
	return view, nil
}

func missionCompletionReadback(tx *sql.Tx, project, missionID, state string, tasks map[string]int) (string, map[string]int) {
	switch state {
	case core.MissionCompleted:
		return "COMPLETED", nil
	case core.MissionPaused:
		return "PAUSED", nil
	case core.MissionActive, core.MissionBlocked:
	default:
		return "UNAVAILABLE", nil
	}
	if len(tasks) == 0 {
		return "NO_TASKS", nil
	}
	for taskState := range tasks {
		if taskState != core.Accepted && taskState != core.Superseded {
			return "WORK_REMAINS", nil
		}
	}
	blockers, err := missionCompletionBlockers(tx, project, missionID)
	if err != nil {
		return "UNCONFIRMED", nil
	}
	if hasMissionCompletionBlockers(blockers) {
		return "BLOCKED", blockers
	}
	return "READY", nil
}

func projectSnapshotDelivery(ctx context.Context, tx *sql.Tx, projectID string) (snapshotDelivery, error) {
	rows, err := tx.QueryContext(ctx, nativeDirectiveBindings+`
		SELECT CASE
		WHEN mission_id IS NULL THEN 'UNATTRIBUTED'
		WHEN state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN','RECONCILED_UNKNOWN','FAILED_DEFINITE','DELIVERED') THEN state
		ELSE 'UNRECOGNIZED' END AS delivery_state, count(*)
		FROM directive_bindings WHERE project_id=? OR (mission_id IS NULL AND state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN'))
		GROUP BY delivery_state`, projectID)
	if err != nil {
		return snapshotDelivery{}, err
	}
	defer rows.Close()
	result := snapshotDelivery{Status: "LOCAL_STATE", States: map[string]int{}}
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return snapshotDelivery{}, err
		}
		if state == "UNATTRIBUTED" {
			// The project scope of these records cannot be established.
			result.Status = "PARTIAL"
			continue
		}
		result.States[state] = count
	}
	return result, rows.Err()
}
