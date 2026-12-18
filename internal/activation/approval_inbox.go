package activation

import (
	"agent-harness/internal/store"
	"errors"
	"sort"
)

// ApprovalInbox reports status-only native waits and isolated protocol audit
// history. No pending prompt is represented as actionable by this projection.
type ApprovalInbox struct {
	ObservationState   string              `json:"observation_state"`
	DispatchGeneration int                 `json:"dispatch_generation"`
	Version            int                 `json:"version"`
	ProjectID          string              `json:"project_id"`
	MissionID          string              `json:"mission_id"`
	GrantVersion       int                 `json:"grant_version"`
	ResponseEnabled    bool                `json:"response_enabled"`
	Action             string              `json:"action"`
	Waits              []ApprovalWait      `json:"waits"`
	Truncated          bool                `json:"truncated"`
	FixtureHistory     store.ApprovalAudit `json:"fixture_history"`
}

type ApprovalWait struct {
	TaskID          string                   `json:"task_id"`
	WorkstreamID    string                   `json:"workstream_id,omitempty"`
	ReservationID   string                   `json:"reservation_id"`
	Role            string                   `json:"role"`
	Profile         store.AgentDefinitionRef `json:"profile,omitzero"`
	TurnID          string                   `json:"turn_id,omitempty"`
	NativeSessionID string                   `json:"native_session_id,omitempty"`
	Category        string                   `json:"category"`
	Status          string                   `json:"status"`
	ExecutionSlot   string                   `json:"execution_slot"`
	ObservedAt      string                   `json:"observed_at,omitempty"`
	WaitingDuration string                   `json:"waiting_duration"`
}

func ProjectApprovalInbox(grant store.CoordinatorGrant, inventory NativeAssignmentInventory, history store.ApprovalAudit) ApprovalInbox {
	view := ApprovalInbox{ObservationState: "STATUS_ONLY", Version: 1, ProjectID: grant.ProjectID, MissionID: grant.MissionID, GrantVersion: grant.Version,
		Action: "For a confirmed wait, review the exact request in the official Codex client connected to the worker runtime. Reconcile unknown observations before acting.", Waits: []ApprovalWait{}, Truncated: inventory.Truncated, FixtureHistory: history}
	for _, item := range inventory.Assignments {
		status, category := "UNKNOWN", "UNCONFIRMED"
		switch item.Execution {
		case "WAITING_ON_APPROVAL":
			category = "APPROVAL"
		case "WAITING_ON_USER_INPUT":
			category = "USER_INPUT"
		case "OBSERVED_ACTIVE", "OBSERVED_IDLE", "COMPLETED_WITHOUT_HANDOFF":
			continue
		default:
			// Unknown and new observation statuses remain visible.
		}
		wait := ApprovalWait{TaskID: item.TaskID, WorkstreamID: item.WorkstreamID, ReservationID: item.ReservationID, Role: item.Role, Profile: item.Profile, Category: category, Status: status, ExecutionSlot: item.ExecutionSlot, ObservedAt: item.CheckedAt, WaitingDuration: "UNKNOWN"}
		if item.NativeInteraction == "NATIVE_CLIENT_REQUIRED" && (category == "APPROVAL" || category == "USER_INPUT") && item.TurnStatus == "inProgress" && item.TurnID != "" && item.NativeSessionID != "" {
			wait.Status = "NATIVE_CLIENT_REQUIRED"
			wait.TurnID, wait.NativeSessionID = item.TurnID, item.NativeSessionID
		}
		if wait.ExecutionSlot == "" {
			wait.ExecutionSlot = "UNKNOWN"
		}
		view.Waits = append(view.Waits, wait)
	}
	sort.SliceStable(view.Waits, func(i, j int) bool {
		return view.Waits[i].Status == "NATIVE_CLIENT_REQUIRED" && view.Waits[j].Status != "NATIVE_CLIENT_REQUIRED"
	})
	return view
}

// ReadApprovalInbox uses the existing validated assignment observer only after
// verifying the restore and dispatch fences. It returns historical metadata
// even while fenced. A changed epoch or grant invalidates the combined view.
func ReadApprovalInbox(db *store.Store, grant store.CoordinatorGrant, inspect func() (NativeAssignmentInventory, error)) (ApprovalInbox, error) {
	before, err := db.CoordinatorApprovalReadState(grant)
	if err != nil {
		return ApprovalInbox{}, err
	}
	var inventory NativeAssignmentInventory
	if before.Available {
		if inspect == nil {
			return ApprovalInbox{}, errors.New("approval observation requires a mission runtime grant")
		}
		inventory, err = inspect()
		if err != nil {
			return ApprovalInbox{}, err
		}
	}
	history, err := db.CoordinatorApprovalAudit(grant)
	if err != nil {
		return ApprovalInbox{}, err
	}
	after, err := db.CoordinatorApprovalReadState(grant)
	if err != nil {
		return ApprovalInbox{}, err
	}
	if before != after {
		return ApprovalInbox{}, errors.New("approval observation context changed; refresh inbox")
	}
	view := ProjectApprovalInbox(grant, inventory, history)
	view.DispatchGeneration = before.Generation
	if !before.Available {
		view.ObservationState = before.Status
		view.Action = "Native observation is fenced. Retain the existing operator recovery path."
	}
	return view, nil
}
