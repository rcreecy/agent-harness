package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

// DirectorBriefing is an inspection projection. Distinct read transactions and
// runtime observations are not an atomic snapshot of the mission.
type DirectorBriefing struct {
	Comparison         string                              `json:"comparison,omitempty"`
	Proposals          []DirectorProposal                  `json:"proposals,omitempty"`
	Outlook            DirectorOutlook                     `json:"outlook"`
	FreeSlots          *int                                `json:"observed_free_slots,omitempty"`
	Lead               *DirectorItem                       `json:"lead,omitempty"`
	Attention          []DirectorItem                      `json:"attention,omitempty"`
	SchemaVersion      int                                 `json:"schema_version"`
	ProjectID          string                              `json:"project_id"`
	MissionID          string                              `json:"mission_id,omitempty"`
	GrantVersion       int                                 `json:"grant_version"`
	MissionVersion     int                                 `json:"mission_version,omitempty"`
	ObservedAt         string                              `json:"observed_at,omitempty"`
	State              string                              `json:"state"`
	Objective          string                              `json:"objective,omitempty"`
	Accepted           *int                                `json:"accepted_with_evidence"`
	AcceptedPartial    bool                                `json:"accepted_partial"`
	TaskStates         map[string]int                      `json:"task_states,omitempty"`
	Evidence           []DirectorEvidence                  `json:"evidence_references"`
	Activity           []DirectorActivity                  `json:"activity"`
	Active             *int                                `json:"observed_active"`
	ActivityPartial    bool                                `json:"activity_partial"`
	DecisionCoverage   string                              `json:"decision_coverage"`
	Recovery           []DirectorRecovery                  `json:"recovery"`
	Decisions          []DirectorItem                      `json:"decisions"`
	Blockers           []DirectorItem                      `json:"blockers"`
	Resources          *store.WorkspaceReservationCapacity `json:"ordinary_workspaces,omitempty"`
	Provisions         *store.NativeWorkerProvisionBudget  `json:"provisions,omitempty"`
	ConcurrencyCeiling int                                 `json:"concurrency_ceiling"`
	Workstreams        []DirectorWorkstream                `json:"workstreams"`
	WorkstreamsPartial bool                                `json:"workstreams_partial"`
	EligiblePartial    bool                                `json:"eligible_partial"`
	Eligible           []DirectorEligible                  `json:"eligible_tasks"`
	NextWork           string                              `json:"next_work"`
	UnattendedOutlook  string                              `json:"unattended_outlook"`
	Limitations        []string                            `json:"limitations"`
	Health             DirectorHealth                      `json:"health"`
	Report             string                              `json:"report_markdown"`
	Brief              string                              `json:"brief"`
}

type DirectorWorkstream struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Held        bool           `json:"held"`
	HoldVersion int            `json:"hold_version"`
	TaskCounts  map[string]int `json:"task_counts"`
}

type DirectorEligible struct {
	Objective         string                   `json:"objective,omitempty"`
	Task              string                   `json:"task_id"`
	Version           int                      `json:"task_version"`
	Workstream        string                   `json:"workstream_id,omitempty"`
	Profile           store.AgentDefinitionRef `json:"profile"`
	WorkspaceStrategy string                   `json:"workspace_strategy"`
}

type DirectorHealth struct {
	ApprovalReadState  string                          `json:"approval_read_state,omitempty"`
	Implementation     string                          `json:"implementation"`
	ActivationMode     string                          `json:"activation_mode"`
	DispatchMode       string                          `json:"dispatch_mode"`
	HookCoverage       string                          `json:"hook_coverage"`
	HookEvent          string                          `json:"hook_event,omitempty"`
	HookAt             string                          `json:"hook_observed_at,omitempty"`
	Scheduler          activation.SchedulerObservation `json:"scheduler_record"`
	RuntimeObservation string                          `json:"runtime_observation"`
	HostedCI           string                          `json:"hosted_ci"`
	ProductiveRecovery string                          `json:"productive_recovery"`
	Scope              string                          `json:"evidence_scope"`
}

type DirectorRecovery struct {
	Workspace          string `json:"workspace_id,omitempty"`
	CapturedRevision   string `json:"captured_revision,omitempty"`
	CaptureTaskVersion int    `json:"capture_task_version,omitempty"`
	Capture            string `json:"capture_state"`
	Verification       string `json:"verification_state"`
	Acceptance         string `json:"acceptance_state"`
	AcceptanceEvidence string `json:"acceptance_evidence_id,omitempty"`
	Cleanup            string `json:"cleanup_state"`
	CleanupObligation  string `json:"cleanup_obligation,omitempty"`
	Summary            string `json:"summary"`
	Outbox             string `json:"outbox_id,omitempty"`
	Reservation        string `json:"reservation_id,omitempty"`
	Request            string `json:"request_id,omitempty"`
	Task               string `json:"task_id,omitempty"`
	Assignment         string `json:"assignment_id,omitempty"`
	Generation         int    `json:"generation,omitempty"`
	OriginalTurn       string `json:"original_turn_id,omitempty"`
	Delivery           string `json:"delivery_state"`
	Receipt            string `json:"receipt_state"`
	NativeState        string `json:"native_state"`
	Handoff            string `json:"handoff_state"`
	TaskState          string `json:"task_state,omitempty"`
	Slot               string `json:"execution_slot,omitempty"`
	LastConfirmed      string `json:"last_confirmed"`
	NextCheck          string `json:"next_supported_check"`
	ObservedAt         string `json:"observed_at,omitempty"`
}

type DirectorEvidence struct {
	Generation int    `json:"generation,omitempty"`
	Task       string `json:"task_id"`
	Evidence   string `json:"evidence_id"`
	Revision   string `json:"revision,omitempty"`
	AcceptedAt string `json:"accepted_at,omitempty"`
	Assurance  string `json:"assurance,omitempty"`
}

type DirectorActivity struct {
	Task        string `json:"task_id"`
	Workstream  string `json:"workstream_id,omitempty"`
	Role        string `json:"role"`
	Reservation string `json:"reservation_id"`
	Turn        string `json:"turn_id,omitempty"`
	Execution   string `json:"execution"`
	Slot        string `json:"slot,omitempty"`
	ObservedAt  string `json:"observed_at,omitempty"`
}

type DirectorItem struct {
	Label          string   `json:"label,omitempty"`
	Deadline       string   `json:"verified_deadline,omitempty"`
	Task           string   `json:"task_id,omitempty"`
	Revision       string   `json:"source_revision,omitempty"`
	Kind           string   `json:"kind"`
	Scope          string   `json:"scope,omitempty"`
	Options        []string `json:"options,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
	Evidence       string   `json:"evidence_id,omitempty"`
	Reference      string   `json:"reference"`
	Version        int      `json:"version,omitempty"`
	Workstream     string   `json:"workstream,omitempty"`
	State          string   `json:"state,omitempty"`
	Condition      string   `json:"release_condition"`
	Owner          string   `json:"owner"`
	Surface        string   `json:"resolution_surface"`
	ObservedAt     string   `json:"observed_at,omitempty"`
}

var (
	directorANSI         = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	directorAuthHeader   = regexp.MustCompile(`(?i)\bauthorization\s*[:=]\s*(?:bearer|basic)\s+[^\s,;]+`)
	directorCredential   = regexp.MustCompile(`(?i)\b(password|passwd|token|api[ _-]?key|secret|authorization)\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;]+)`)
	directorSecretMarker = regexp.MustCompile(`(?i)\b(?:secret|token|password)_[a-z0-9_-]+\b`)
	directorLink         = regexp.MustCompile(`\[([^\]\r\n]*)\]\([^\r\n)]*\)`)
	directorURI          = regexp.MustCompile(`(?i)\b(?:[a-z][a-z0-9+.-]*://|javascript:|data:|mailto:|file:)[^\s<>]+|\bwww\.[^\s<>]+`)
	directorTraversal    = regexp.MustCompile(`(?i)(^|[\s="'([{:])[^ \t\r\n"'<>|]*[\\/]\.\.[\\/][^\s"'<>|]*`)
	directorQuotedPath   = regexp.MustCompile(`(?i)"(?:[a-z]:[\\/]|[\\/]{2}|[\\/]|~[\\/]|\.\.[\\/])[^"\r\n]*"|'(?:[a-z]:[\\/]|[\\/]{2}|[\\/]|~[\\/]|\.\.[\\/])[^'\r\n]*'`)
	directorPrivatePath  = regexp.MustCompile(`(?i)(^|[\s="'([ {:\x60])(?:[a-z]:[\\/]|[\\/]{2}|[\\/]|~[\\/]|\.\.[\\/])[^\s"'<>|]*`)
)

// Only free-text display fields pass through this screen. Canonical identity
// fields retain their original value. Unlabeled secrets remain a producer risk.
func directorText(s string) string {
	s = directorANSI.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
	s = directorAuthHeader.ReplaceAllString(s, "authorization=[redacted]")
	s = directorCredential.ReplaceAllString(s, "${1}=[redacted]")
	s = directorSecretMarker.ReplaceAllString(s, "[redacted]")
	s = directorLink.ReplaceAllString(s, "${1} [link omitted]")
	s = directorURI.ReplaceAllString(s, "[link omitted]")
	s = directorTraversal.ReplaceAllString(s, "${1}[path omitted]")
	s = directorQuotedPath.ReplaceAllString(s, "[path omitted]")
	s = directorPrivatePath.ReplaceAllString(s, "${1}[path omitted]")
	s = strings.NewReplacer("<", "‹", ">", "›", "`", "'", "][", "] [").Replace(s)
	return directorClip(strings.Join(strings.Fields(s), " "), 512)
}
func directorClip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func (v *DirectorBriefing) finish() {
	directorResourceBlockers(v)
	rankDirector(v)
	projectDirectorOutlook(v)
	v.Comparison = "Progress comparison unavailable without a compatible authorized snapshot."
	v.Proposals = briefingProposals(*v)
	v.Brief = directorBriefText(*v)
	for i := range v.Recovery {
		finalizeDirectorRecovery(&v.Recovery[i], v.Evidence)
	}
	sort.Slice(v.Activity, func(i, j int) bool { return v.Activity[i].Reservation < v.Activity[j].Reservation })
	sort.Slice(v.Evidence, func(i, j int) bool { return v.Evidence[i].Task < v.Evidence[j].Task })
	v.Report = directorReport(*v)
}

func projectDirector(grant store.CoordinatorGrant, mission store.CoordinatorMissionAvailability, progress *store.MissionProgress,
	inventory *activation.NativeAssignmentInventory, fresh *store.FreshWork, budget *store.NativeWorkerProvisionBudget, now time.Time) DirectorBriefing {
	return projectDirectorScope(grant.ProjectID, grant.MissionID, grant.Version, grant.MaxConcurrency, mission, progress, inventory, fresh, budget, now)
}

func projectDirectorScope(project, missionID string, grantVersion, concurrency int, mission store.CoordinatorMissionAvailability, progress *store.MissionProgress,
	inventory *activation.NativeAssignmentInventory, fresh *store.FreshWork, budget *store.NativeWorkerProvisionBudget, now time.Time) DirectorBriefing {
	v := DirectorBriefing{SchemaVersion: 1, ProjectID: project, MissionID: missionID, GrantVersion: grantVersion,
		MissionVersion: mission.Version, State: mission.State, Objective: directorText(mission.Objective),
		ConcurrencyCeiling: concurrency, Provisions: budget, NextWork: "Unknown; inspect current context.",
		UnattendedOutlook: "Unattended starts and future progress are unconfirmed.",
		Limitations: []string{"Source reads are separately observed; collection time is not worker activity time.",
			"Usage, ETA and comparable prior baseline unavailable."}, Blockers: []DirectorItem{}}
	if !now.IsZero() {
		v.ObservedAt = now.UTC().Format(time.RFC3339Nano)
	}
	v.Health = directorHealth(inventory)
	v.AcceptedPartial = progress == nil
	if progress != nil {
		n := 0
		for _, a := range progress.AcceptedTasks.Items {
			if a.Acceptance.Status == "RECORDED" && a.Acceptance.EvidenceID != "" {
				n++
				v.Evidence = append(v.Evidence, DirectorEvidence{Task: a.ID, Generation: a.Generation, Evidence: a.Acceptance.EvidenceID, Revision: a.Acceptance.Revision, AcceptedAt: a.Acceptance.AcceptedAt, Assurance: a.Acceptance.Assurance})
			}
		}
		v.Accepted = &n
		v.AcceptedPartial = progress.AcceptedTasks.Truncated || progress.TaskStates["ACCEPTED"] != n
		v.TaskStates = progress.TaskStates
		for cause, count := range progress.CompletionBlockers {
			if count > 0 {
				v.Blockers = append(v.Blockers, DirectorItem{Kind: "MISSION_CLOSEOUT", Scope: "MISSION", Reference: directorText(cause), State: fmt.Sprintf("%d outstanding", count), Condition: "Resolve the recorded completion blocker.", Owner: "COORDINATOR", Surface: "coordinator_context"})
			}
		}
		for _, b := range progress.TaskBlockers.Items {
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "TASK_DEPENDENCY", Label: directorText(b.DisplayObjective), Scope: "TASK", Reference: b.TaskID, Task: b.TaskID, Version: b.TaskVersion, Workstream: b.WorkstreamID,
				State: directorText(b.Cause), Condition: directorText(b.UnblockCondition), Owner: "UNKNOWN", Surface: "coordinator_task_neighborhood"})
		}
		if progress.TaskBlockers.Truncated || progress.BlockingFindings.Truncated {
			v.Limitations = append(v.Limitations, "Blocker coverage partial.")
		}
		for _, f := range progress.BlockingFindings.Items {
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "BLOCKING_FINDING", Scope: "TASK", Reference: f.ID, Task: f.TaskID, Revision: f.Revision, State: f.Impact, Condition: "Resolve finding with existing independent evidence gate.", Owner: "COORDINATOR", Surface: "coordinator_task_neighborhood"})
		}
	}
	v.ActivityPartial = inventory == nil
	if inventory != nil {
		n := 0
		v.ActivityPartial = inventory.Truncated
		for _, a := range inventory.Assignments {
			v.Activity = append(v.Activity, DirectorActivity{Task: a.TaskID, Workstream: a.WorkstreamID, Role: a.Role, Reservation: a.ReservationID, Turn: a.TurnID, Execution: a.Execution, Slot: a.ExecutionSlot, ObservedAt: a.CheckedAt})
			switch a.Execution {
			case "OBSERVED_ACTIVE":
				n++
			case "COMPLETED_WITHOUT_HANDOFF":
				v.Blockers = append(v.Blockers, DirectorItem{Kind: "MISSING_HANDOFF", Reference: a.ReservationID, Scope: "ASSIGNMENT", Workstream: a.WorkstreamID, Condition: "Inspect the original turn and handoff evidence; retain custody.", Owner: "COORDINATOR", Surface: "coordinator_native_assignments"})
			case "OBSERVED_IDLE", "WAITING_ON_APPROVAL", "WAITING_ON_USER_INPUT":
			default:
				v.ActivityPartial = true
			}
		}
		if n > 0 || !v.ActivityPartial {
			v.Active = &n
		}
	}
	v.EligiblePartial = fresh == nil || fresh.Truncated
	if fresh != nil {
		v.NextWork = fresh.State
		v.Resources = fresh.WorkspaceReservationCapacity
		for _, task := range fresh.Tasks {
			v.Eligible = append(v.Eligible, DirectorEligible{Task: task.TaskID, Objective: directorText(task.Objective), Version: task.ExpectedVersion, Workstream: task.WorkstreamID, Profile: task.Profile, WorkspaceStrategy: task.WorkspaceStrategy})
		}
		for _, b := range fresh.Blocked {
			condition := "Check recorded eligibility and prerequisites."
			switch b.Cause {
			case "SHARED_GIT_PATH_HELD":
				condition = "Another mission holds an unresolved Git scope overlapping " + directorText(b.ConflictPath) + ". Wait for its recorded settlement or archive."
			case "SHARED_GIT_SCOPE_UNCONFIRMED":
				condition = "Reconcile the other mission's managed Git scope before starting this edit."
			}
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "FRESH_WORK_BLOCKED", Scope: "TASK", Reference: b.TaskID, State: directorText(b.Cause), Condition: condition, Owner: "COORDINATOR", Surface: "coordinator_context"})
		}
		if fresh.Truncated {
			v.Limitations = append(v.Limitations, "Fresh work inventory partial.")
		}
	}
	if mission.State == "COMPLETED" {
		v.NextWork = "Mission completed; inspect retained evidence."
	}
	if mission.InitializationPending {
		v.NextWork = "Draft an objective; initialization requires existing authority."
	}
	v.finish()
	return v
}

func (s *Server) readDirectorBriefing(grant store.CoordinatorGrant) (DirectorBriefing, error) {
	return s.readDirectorBriefingWithMetadata(grant, true)
}
func (s *Server) readDirectorBriefingWithMetadata(grant store.CoordinatorGrant, includeProjectMetadata bool) (DirectorBriefing, error) {
	ctx := s.observationContext
	if ctx == nil {
		ctx = context.Background()
	}
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return DirectorBriefing{}, errors.New("director briefing requires mission management authority")
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := ctx.Err(); err != nil {
			return DirectorBriefing{}, err
		}
		mission, err := s.Store.CoordinatorMissionAvailability(grant)
		if err != nil {
			return DirectorBriefing{}, errors.New("director briefing context unavailable")
		}
		var progress *store.MissionProgress
		if p, err := s.Store.CoordinatorMissionProgress(grant); err == nil {
			progress = &p
		}
		var inventory *activation.NativeAssignmentInventory
		state, stateErr := s.Store.CoordinatorApprovalReadState(grant)
		if s.InspectNativeAssignments != nil && stateErr == nil && state.Available {
			if p, err := s.InspectNativeAssignments(ctx); err == nil {
				inventory = &p
			}
		}
		if err := ctx.Err(); err != nil {
			return DirectorBriefing{}, err
		}
		if inventory == nil {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			items, _, err := s.Store.CoordinatorNativeAssignmentInventory(ctx, grant)
			cancel()
			if err == nil {
				// Durable assignments alone cannot establish a live observation.
				inventory = &activation.NativeAssignmentInventory{Truncated: true}
				for _, item := range items {
					inventory.Assignments = append(inventory.Assignments, activation.NativeAssignmentStatus{NativeAssignmentInventoryItem: item, Execution: "UNKNOWN"})
				}
			}
		}
		var fresh *store.FreshWork
		if s.LaunchFreshWriter != nil || s.LaunchFreshSnapshotReviewer != nil {
			if p, err := s.Store.CoordinatorFreshWork(grant, s.LaunchFreshWriter != nil, s.LaunchFreshSnapshotReviewer != nil); err == nil {
				fresh = &p
			}
		}
		var budget *store.NativeWorkerProvisionBudget
		if p, err := s.Store.CoordinatorNativeWorkerProvisionBudget(grant); err == nil {
			budget = &p
		}
		requests, requestErr := s.Store.CoordinatorNativeWorkerRequests(grant)
		// The target reader verifies the receipt binding without replaying or
		// contacting native Codex. Absence does not imply failed delivery.
		targets := map[string]store.FreshRecoveryTarget{}
		for _, a := range inventoryAssignments(inventory) {
			if a.StartReceiptUnconfirmed || a.StartedTurnID != "" {
				if t, err := s.Store.FreshRecoveryTarget(grant, a.ReservationID); err == nil && t.Assignment.ID == a.AssignmentID && t.Assignment.TaskID == a.TaskID && t.Workspace.ID == a.WorkspaceID && t.Assignment.Generation == a.Generation {
					targets[a.ReservationID] = t
				}
			}
		}
		recoveryEvidence := s.readDirectorRecoveryEvidence(grant, inventory)
		workstreams, workstreamsErr := s.Store.CoordinatorWorkstreams(grant)
		reviews, more, reviewErr := s.Store.CoordinatorPendingNativeReviews(grant)
		health := directorHealth(inventory)
		var freeSlots *int
		if includeProjectMetadata {
			if snapshot, err := s.Store.ProjectSnapshot(grant.ProjectID); err == nil {
				health.DispatchMode = directorText(snapshot.DispatchMode)
				used, usedOK := snapshot.AssignmentCapacity["live_assignments"]
				limit, limitOK := snapshot.AssignmentCapacity["effective_limit"]
				if usedOK && limitOK {
					n := max(0, min(limit, grant.MaxConcurrency)-used)
					freeSlots = &n
				}
				health.HookCoverage = directorText(snapshot.HookObservation.Coverage)
				health.HookEvent = directorText(snapshot.HookObservation.EventName)
				health.HookAt = directorText(snapshot.HookObservation.RecordedAt)
			}
			if s.ProjectRuntime != nil {
				mode, scheduler := s.ProjectRuntime()
				health.ActivationMode = directorText(mode)
				health.Scheduler = activation.SchedulerObservation{RecordedCheck: directorText(scheduler.RecordedCheck), Registration: directorText(scheduler.Registration), AutonomousContinuation: directorText(scheduler.AutonomousContinuation), WakeExpiresAt: directorText(scheduler.WakeExpiresAt)}
			}
		}
		reviewComplete := reviewErr == nil && !more
		after, err := s.Store.CoordinatorMissionAvailability(grant)
		if err != nil {
			return DirectorBriefing{}, errors.New("director briefing context unavailable")
		}
		afterState, afterStateErr := s.Store.CoordinatorApprovalReadState(grant)
		if mission == after && stateErr == nil && afterStateErr == nil && state == afterState {
			v := projectDirector(grant, mission, progress, inventory, fresh, budget, time.Now())
			v.Health = health
			v.Health.ApprovalReadState = state.Status
			v.FreeSlots = freeSlots
			addDirectorDecisions(&v, inventory, reviews, reviewComplete)
			addDirectorRecovery(&v, inventory, requests, requestErr == nil)
			for i := range v.Recovery {
				r := &v.Recovery[i]
				if obs, ok := recoveryEvidence[r.Reservation]; ok {
					applyDirectorCapture(r, obs.Capture)
					r.Cleanup = obs.Cleanup
					r.CleanupObligation = obs.Obligation
				}
				if target, ok := targets[r.Reservation]; ok && target.StartedTurnID == r.OriginalTurn {
					r.Outbox = target.OutboxID
					if target.StartedTurnID != "" {
						r.Receipt = "EXACT_RECEIPT_VERIFIED"
					}
				}
			}
			v.WorkstreamsPartial = workstreamsErr != nil || workstreams.Truncated
			for _, w := range workstreams.Items {
				v.Workstreams = append(v.Workstreams, DirectorWorkstream{ID: w.ID, Name: directorText(w.Name), Held: w.Held, HoldVersion: w.HoldVersion, TaskCounts: w.TaskCounts})
				if w.Held {
					v.Blockers = append(v.Blockers, DirectorItem{Kind: "WORKSTREAM_HOLD", Scope: "WORKSTREAM", Reference: w.ID, Workstream: w.ID, Label: directorText(w.Name), Version: w.HoldVersion, Owner: "COORDINATOR", Condition: "Existing workstream hold must be cleared through its authorized control.", Surface: "coordinator_workstreams"})
				}
			}
			sort.Slice(v.Workstreams, func(i, j int) bool { return v.Workstreams[i].ID < v.Workstreams[j].ID })
			v.finish()
			return v, nil
		}
	}
	v := DirectorBriefing{SchemaVersion: 1, ProjectID: grant.ProjectID, State: "PARTIAL", AcceptedPartial: true, ActivityPartial: true,
		NextWork: "Refresh coordinator context.", UnattendedOutlook: "Future progress is unknown."}
	v.finish()
	return v, nil
}

func addDirectorDecisions(v *DirectorBriefing, inventory *activation.NativeAssignmentInventory, reviews []store.PendingNativeReview, reviewComplete bool) {
	v.DecisionCoverage = "PARTIAL"
	if inventory != nil && !v.ActivityPartial && reviewComplete {
		v.DecisionCoverage = "OBSERVED_NATIVE_WAITS_AND_PENDING_REVIEWS"
	}
	for _, r := range reviews {
		v.Decisions = append(v.Decisions, DirectorItem{Kind: "PROTECTED_REVIEW", Reference: r.TaskID, Task: r.TaskID, Version: r.Version, Evidence: r.EvidenceID,
			Scope: "TASK", State: r.Outcome, Owner: "DIRECTOR", Condition: "Inspect exact report and record independent disposition.",
			Surface: "protected operator review procedure", Recommendation: "Inspect the exact report and independent evidence before deciding.", Options: []string{"Accept if independently verified", "Decline or request remediation", "Defer"}})
	}
	if inventory != nil {
		for _, a := range inventory.Assignments {
			if (a.Execution == "WAITING_ON_APPROVAL" || a.Execution == "WAITING_ON_USER_INPUT") &&
				a.NativeInteraction == "NATIVE_CLIENT_REQUIRED" && a.TurnStatus == "inProgress" && a.TurnID != "" && a.NativeSessionID != "" {
				v.Decisions = append(v.Decisions, DirectorItem{Kind: "NATIVE_INTERACTION", Reference: a.ReservationID, Task: a.TaskID,
					Scope: "ASSIGNMENT", Workstream: a.WorkstreamID, State: a.Execution, Owner: "NATIVE_OPERATOR",
					Condition: "Inspect original pending request in official Codex client.",
					Surface:   "official native Codex client", Options: []string{"Inspect native choices", "Defer"}, ObservedAt: a.CheckedAt})
			}
		}
	}
	normalizeDirectorDecisions(v)
}

func addDirectorRecovery(v *DirectorBriefing, inventory *activation.NativeAssignmentInventory, requests []store.NativeWorkerRequest, requestsRead bool) {
	scoped := make([]store.NativeWorkerRequest, 0, len(requests))
	for _, r := range requests {
		if r.ProjectID == v.ProjectID && r.MissionID == v.MissionID {
			scoped = append(scoped, r)
		} else {
			requestsRead = false
		}
	}
	if len(requests) >= 10 {
		v.Limitations = append(v.Limitations, "Recent worker request read is bounded; absence beyond the window is unknown.")
	}
	if !requestsRead {
		v.Limitations = append(v.Limitations, "Recent worker request read unavailable.")
	}
	requests = scoped
	for _, a := range inventoryAssignments(inventory) {
		r := DirectorRecovery{Reservation: a.ReservationID, Task: a.TaskID, Assignment: a.AssignmentID, Generation: a.Generation, Workspace: a.WorkspaceID,
			OriginalTurn: a.StartedTurnID, Delivery: a.DeliveryState, NativeState: a.Execution, Receipt: "UNCONFIRMED", Handoff: "UNCONFIRMED",
			TaskState: a.TaskState, Slot: a.ExecutionSlot, LastConfirmed: "Recorded assignment", NextCheck: "Inspect exact reservation in coordinator_native_assignments.", ObservedAt: a.CheckedAt}
		if a.StartedTurnID != "" && !a.StartReceiptUnconfirmed {
			r.Receipt = "RECORDED"
			r.LastConfirmed = "Recorded original turn identity"
		}
		if a.StartReceiptUnconfirmed {
			r.NextCheck = "Inspect original reservation and durable receipt; retain uncertainty and custody."
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "UNCERTAIN_DELIVERY", Reference: a.ReservationID, Scope: "ASSIGNMENT", Owner: "COORDINATOR", Condition: "Recover exact original receipt through existing authorized procedure.", Surface: "coordinator_native_assignments"})
		}
		if a.AssignmentState == "HANDOFF" {
			r.Handoff = "RECORDED_CLAIM"
			r.LastConfirmed = "Recorded handoff claim"
			r.NextCheck = "Inspect exact capture and independent acceptance evidence."
		}
		if a.ArtifactHandoffMissing {
			r.Handoff = "MISSING"
			r.NextCheck = "Inspect original terminal turn and recorded handoff. Retain custody."
		}
		for _, request := range requests {
			if request.ID == a.ReservationID {
				r.Request = request.RequestID
				break
			}
		}
		v.Recovery = append(v.Recovery, r)
	}
	for _, request := range requests {
		if request.State != "UNKNOWN" && request.State != "PENDING" {
			continue
		}
		found := false
		for _, r := range v.Recovery {
			if r.Reservation == request.ID {
				found = true
				break
			}
		}
		if !found {
			v.Blockers = append(v.Blockers, DirectorItem{Kind: "ALLOCATION_UNRESOLVED", Scope: "ASSIGNMENT", Reference: request.ID, State: request.State, Owner: "COORDINATOR", Condition: "Inspect the original allocation request and retain custody.", Surface: "coordinator_context"})
			v.Recovery = append(v.Recovery, DirectorRecovery{Reservation: request.ID, Request: request.RequestID,
				Delivery: request.State, Receipt: "UNCONFIRMED", NativeState: "UNKNOWN", Handoff: "UNCONFIRMED", LastConfirmed: "Recorded allocation request",
				NextCheck: "Inspect current grant and original recorded request identity in coordinator_context. Retain custody."})
		}
	}
	sort.Slice(v.Recovery, func(i, j int) bool { return v.Recovery[i].Reservation < v.Recovery[j].Reservation })
	v.Limitations = append(v.Limitations, "Current assignment inventory cannot establish historical expiry or disposition; absence proves neither a native decision nor a handoff. No recovery action ran.")
}

func inventoryAssignments(inventory *activation.NativeAssignmentInventory) []activation.NativeAssignmentStatus {
	if inventory == nil {
		return nil
	}
	return inventory.Assignments
}

func directorHealth(inventory *activation.NativeAssignmentInventory) DirectorHealth {
	h := DirectorHealth{Implementation: "READ_ONLY_PROJECTION", ActivationMode: "UNKNOWN", DispatchMode: "UNKNOWN", HookCoverage: "UNKNOWN",
		Scheduler:          activation.SchedulerObservation{RecordedCheck: "UNKNOWN", Registration: "UNKNOWN", AutonomousContinuation: "UNKNOWN"},
		RuntimeObservation: "UNKNOWN", HostedCI: "NOT_OBSERVED_BY_THIS_READ", ProductiveRecovery: "QUALIFICATION_NOT_ESTABLISHED_BY_THIS_READ",
		Scope: "Project metadata and separately observed current mission assignments"}
	for _, a := range inventoryAssignments(inventory) {
		if a.CheckedAt != "" && (a.Execution == "OBSERVED_ACTIVE" || a.Execution == "OBSERVED_IDLE" || a.Execution == "WAITING_ON_APPROVAL" || a.Execution == "WAITING_ON_USER_INPUT") {
			h.RuntimeObservation = "SOME_ASSIGNMENTS_OBSERVED"
			break
		}
	}
	return h
}

// Render the handoff from the same projection; indented literal text keeps
// untrusted strings inert in Markdown. Exact native contents are not collected.
func directorReport(v DirectorBriefing) string {
	var b strings.Builder
	b.WriteString("# Director handoff\n\n")
	line := func(s string) { b.WriteString("    " + directorText(s) + "\n") }
	line(fmt.Sprintf("Project %s | mission %s | grant %d | mission version %d", v.ProjectID, v.MissionID, v.GrantVersion, v.MissionVersion))
	if v.ObservedAt != "" {
		line("Collected " + v.ObservedAt)
	} else {
		line("Collection time unknown")
	}
	for _, s := range strings.Split(v.Brief, "\n") {
		line(s)
	}
	b.WriteString("\n## Decisions and blockers\n\n")
	for _, i := range v.Attention {
		line(directorItemExplanation(v, i))
		line("Scoped reference: " + i.Reference + " | " + i.Owner)
	}
	b.WriteString("\n## Advisory options (no recorded approval)\n\n")
	for _, p := range v.Proposals {
		line(p.Trigger)
		line(p.Impact)
		line(p.Recommendation)
		for _, opt := range p.Options {
			line(opt)
		}
	}
	b.WriteString("\n## Activity and recovery\n\n")
	for _, a := range v.Activity {
		line(a.Task + " | " + a.Reservation + " | " + a.Execution + " | slot " + a.Slot + " | " + a.ObservedAt)
	}
	for _, r := range v.Recovery {
		line(r.Task + " | " + r.Reservation + " | " + r.Outbox + " | " + r.OriginalTurn)
		line(r.Summary)
		line("Next inspection: " + r.NextCheck)
	}
	for _, w := range v.Workstreams {
		line(fmt.Sprintf("Workstream %s | held %t", w.ID, w.Held))
	}
	for _, task := range v.Eligible {
		line(fmt.Sprintf("Eligible choice %s v%d | %s@%d", task.Task, task.Version, task.Profile.Name, task.Profile.Version))
	}
	b.WriteString("\n## Retained evidence\n\n")
	for _, e := range v.Evidence {
		line(e.Task + " | " + e.Evidence + " | " + e.Revision + " | " + e.Assurance)
	}
	b.WriteString("\n## Outlook\n\n")
	line(v.UnattendedOutlook)
	for _, stop := range v.Outlook.Stops {
		line(stop)
	}
	b.WriteString("\n## Health and limits\n\n")
	line("Activation record: " + v.Health.ActivationMode)
	line("Dispatch record: " + v.Health.DispatchMode)
	line("Scheduler registration: " + v.Health.Scheduler.Registration)
	line("Hook observation: " + v.Health.HookCoverage + " " + v.Health.HookEvent + " " + v.Health.HookAt)
	line("Runtime observation: " + v.Health.RuntimeObservation)
	line("Hosted CI: " + v.Health.HostedCI)
	line("Productive recovery: " + v.Health.ProductiveRecovery)
	for _, s := range v.Limitations {
		line(s)
	}
	return b.String()
}
