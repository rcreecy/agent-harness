package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"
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
	counts, stateDetailsOmitted, err := projectSnapshotTaskStates(ctx, tx, projectID)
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
		LEFT JOIN task_blockers b ON b.task_id=t.id AND t.state='BLOCKED' AND b.blocked_version=t.version AND b.resolved_at IS NULL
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

func projectSnapshotTaskStates(ctx context.Context, tx *sql.Tx, projectID string) (map[string]int, bool, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT CASE WHEN t.state IN ('PENDING','READY','ASSIGNED','RUNNING','VERIFYING','ACCEPTED','BLOCKED',
			'WAITING','ESCALATED','CANCELLED','SUPERSEDED') THEN t.state ELSE 'UNKNOWN' END AS bounded_state, count(*)
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=? GROUP BY bounded_state`, projectID)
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
