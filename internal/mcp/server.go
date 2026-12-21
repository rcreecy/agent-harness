package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

const MaxMessageBytes = 256 * 1024

type Server struct {
	// Only approved disposable manual planning connections and fixtures enable this adapter.
	ProjectReadMembershipEnabled bool
	ConfirmProjectReadMembership func() error
	RotateMission                func(target, request string, revision int) (store.MissionRotationReceipt, error)
	RefreshCoordinator           func(method, tool string) (*Server, func() error, error)
	RequireGrantVersion          bool

	ConfirmPendingWorkspaceCleanup func() (string, error)

	Store                         *store.Store
	Project                       string
	Coordinator                   *store.CoordinatorGrant
	DispatchMission               func(requestID string) (map[string]any, error)
	FillCapacity                  func(requestID string, limit int) (store.MissionDispatchBatch, error)
	FillAcceptedCapacity          func(evidenceID string, limit int) (store.MissionDispatchBatch, error)
	FillApprovedReviewCapacity    func(evidenceID string) (store.MissionDispatchBatch, error)
	RetryDirective                func(outboxID, requestID string) (map[string]any, error)
	VerifyArtifact                func(taskID string, version int, revision string) (map[string]any, error)
	VerifyArtifactForContinuation func(taskID string, version int, revision string) (map[string]any, error)
	PrepareIntegration            func(request, left, right, base string) (store.IntegrationCandidate, error)
	ObserveIntegrationInputs      func() (map[string]any, error)
	CheckIntegration              func(id, revision string) (map[string]any, error)
	AcceptIntegration             func(id, revision string, continueAfter bool) (store.IntegrationAcceptance, error)
	ProvisionReviewer             func(requestID string) (store.NativeWorkerReservation, error)
	ProvisionSnapshotReviewer     func(requestID, workspaceID, taskID string, version int) (store.NativeWorkerReservation, error)
	LaunchFreshSnapshotReviewer   func(requestID, workspaceID, taskID string, version int, resume bool) (map[string]any, error)
	RecoverFreshExecution         func(reservationID string) (map[string]any, error)
	SettleCaptureReview           func(reservationID, evidenceID string, failedOnly bool) (map[string]any, error)
	PrepareCaptureSnapshot        func(requestID, sourceWorkspaceID, reviewTaskID string) (store.Workspace, error)
	ProvisionImplementation       func(requestID string) (store.NativeWorkerReservation, error)
	ProvisionWorkspaceWriter      func(request, workspaceID, taskID string, version int) (store.NativeWorkerReservation, error)
	LaunchFreshWriter             func(request, workspaceID, taskID string, version int, resume bool) (map[string]any, error)
	AdoptUnassignedWriter         func(reservationID string) (store.NativeWorkerReservation, error)
	PrepareWorkspace              func(request, workstreamID, strategy string) (store.Workspace, error)
	InspectWorker                 func(reservationID string) (any, error)
	InspectNativeAssignments      func() (activation.NativeAssignmentInventory, error)
	RetireReviewer                func(reservationID string) (any, error)
	RetireUnusedWriter            func(reservationID string) (any, error)
	InterruptReviewer             func(reservationID, turnID, requestID string) (store.NativeInterruptAttempt, error)
	InterruptWriter               func(reservationID, turnID, requestID string) (store.NativeInterruptAttempt, error)
	PauseManagedWriterGoal        func(reservationID, requestID string) (store.NativeGoalPauseAttempt, error)
	PreviewWorkspaceCleanup       func(workspaceID string) (any, error)
	ObserveWorkspaceStorage       func() (any, error)
	CleanupWorkspace              func(workspaceID string, expectedVersion int) (store.Workspace, error)
	CaptureWorkspaceArtifact      func(workspaceID, taskID string, expectedVersion int) (store.WorkspaceArtifactCapture, error)
	CaptureDirectoryDeliverable   func(workspaceID, digest string, expectedVersion int) (store.DirectoryDeliverable, error)
	RetireCompletedManagedWriter  func(reservationID string, cleanup bool) (any, error)
	ProjectRuntime                func() (string, activation.SchedulerObservation)
	ReviewArtifactRoot            func() (string, error)
	ReadCommittedPrerequisite     func(store.CommittedPrerequisiteTarget) ([]byte, error)
	MeasureWorkerDeliverable      func(store.Workspace) (store.DirectoryDeliverableMeasurement, error)
	ReadAcceptedCommittedArtifact func(taskID, evidenceID, path string) (store.AcceptedCommittedArtifact, error)
	RuntimeID                     string
	ProcessID                     int
	ProcessStartedAt              string
}

func (s *Server) writerIdentity() *store.WriterIdentity {
	if strings.TrimSpace(s.RuntimeID) == "" || s.ProcessID < 1 || strings.TrimSpace(s.ProcessStartedAt) == "" {
		return nil
	}
	return &store.WriterIdentity{RuntimeID: s.RuntimeID, ProcessID: s.ProcessID, ProcessStartedAt: s.ProcessStartedAt}
}

func DefaultWriterIdentityForProcess() store.WriterIdentity {
	return store.WriterIdentity{RuntimeID: core.NewID(), ProcessID: os.Getpid(), ProcessStartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string      `json:"jsonrpc"`
	ID      interface{} `json:"id,omitempty"`
	Result  interface{} `json:"result,omitempty"`
	Error   interface{} `json:"error,omitempty"`
}

func (s *Server) Serve(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), MaxMessageBytes)
	enc := json.NewEncoder(out)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req request
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			if err := enc.Encode(response{JSONRPC: "2.0", Error: rpcError(-32700, "invalid JSON")}); err != nil {
				return err
			}
			continue
		}
		var trailing interface{}
		if err := decoder.Decode(&trailing); err != io.EOF || !validID(req.ID) {
			if len(req.ID) > 0 {
				if err := enc.Encode(response{JSONRPC: "2.0", ID: nil, Error: rpcError(-32600, "invalid request framing or id")}); err != nil {
					return err
				}
			}
			continue
		}
		if req.JSONRPC != "2.0" || req.Method == "" {
			if len(req.ID) > 0 {
				if err := enc.Encode(response{JSONRPC: "2.0", ID: rawID(req.ID), Error: rpcError(-32600, "invalid request")}); err != nil {
					return err
				}
			}
			continue
		}
		if strings.HasPrefix(req.Method, "notifications/") || len(req.ID) == 0 {
			continue
		}
		server, adopt, err := s.requestServer(req.Method, req.Params)
		var result interface{}
		if err == nil {
			result, err = server.dispatch(req.Method, req.Params)
			if err == nil && adopt != nil {
				err = adopt()
			}
		}
		resp := response{JSONRPC: "2.0", ID: rawID(req.ID)}
		if err != nil {
			resp.Error = rpcError(-32602, err.Error())
		} else {
			resp.Result = result
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
		if err == nil && adopt != nil {
			if err := enc.Encode(map[string]string{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"}); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func (s *Server) requestServer(method string, raw json.RawMessage) (*Server, func() error, error) {
	if s.RefreshCoordinator == nil || method != "tools/list" && method != "tools/call" {
		return s, nil, nil
	}
	var envelope map[string]json.RawMessage
	if method == "tools/call" {
		_ = json.Unmarshal(raw, &envelope)
	}
	return s.RefreshCoordinator(method, coordinatorCallName(envelope))
}

func coordinatorCallName(envelope map[string]json.RawMessage) string {
	name := firstString(envelope, "name", "tool", "tool_name", "toolName")
	return name[strings.LastIndexByte(name, '/')+1:]
}

func (s *Server) dispatch(method string, raw json.RawMessage) (interface{}, error) {
	switch method {
	case "initialize":
		tools := map[string]interface{}{}
		if s.RefreshCoordinator != nil {
			tools["listChanged"] = true
		}
		return map[string]interface{}{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]interface{}{"tools": tools},
			"serverInfo":      map[string]string{"name": "agent-harness", "version": "0.1.0"},
		}, nil
	case "tools/list":
		available := []interface{}{
			map[string]interface{}{"name": "project_status", "description": "Read the configured project's recovery snapshot, including recent task blockers and recorded acceptance evidence. Activation mode describes native dispatch configuration and dispatch mode describes the local database fence. No IDs are required.", "inputSchema": objectSchemaRequired(map[string]string{})},
			map[string]interface{}{"name": "mission_continue", "description": "Evaluate one durable mission continuation decision for an enrolled coordinator; it never retries unknown delivery or creates work.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "mission_id": "string", "request_id": "string", "session_id": "string"}, "project_id", "mission_id", "request_id", "session_id")},
			map[string]interface{}{"name": "session_register", "description": "Register this cooperative session provisionally for a project and role; this is not authentication or production approval.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "session_id": "string", "role": "string"}, "project_id", "session_id", "role")},
			map[string]interface{}{"name": "reconcile_get", "description": "List bounded READY work for the registered session role.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "session_id": "string", "limit": "string"}, "project_id", "session_id", "limit")},
			map[string]interface{}{"name": "task_claim", "description": "Claim one READY task for an explicitly registered session with version and role fencing. Apply any returned agent definition only within the task and authorized policies.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "session_id": "string", "expected_version": "string", "request_id": "string"}, "project_id", "task_id", "session_id", "expected_version", "request_id")},
			map[string]interface{}{"name": "task_writer_heartbeat", "description": "Record a bounded heartbeat for the exact local MCP runtime that claimed an assignment; this never authorizes takeover.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "assignment_id": "string", "generation": "string", "session_id": "string"}, "project_id", "task_id", "assignment_id", "generation", "session_id")},
			map[string]interface{}{"name": "task_delivery_status", "description": "Read exact live delivery, required gate and prerequisite references. A submitted queue includes a cooperative receipt_digest for the exact binding. For a fresh execution, set wait_for_receipt to the string true to wait up to 30 seconds for the original native receipt, with no other selector. Expiry leaves the delivery state unchanged. Set measure_deliverable to the string true to read your fresh artifact directory's deliverable SHA-256 and size before handoff, with no prerequisite selector. Otherwise request one direct prerequisite by prerequisite_artifact_id for an approved shared report, prerequisite_deliverable_id for an approved shared file, or prerequisite_git_evidence_id for an exact accepted Git blob or the frozen rejected capture of this authorized fresh repair. For open-ended Git, also provide prerequisite_git_path to select one measured file. Reading a rejected capture does not accept it. A fresh direct capture reviewer can select its exact pinned file with review_capture_path to read bounded measured Git bytes without shell commands. This read does not attest a review.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "assignment_id": "string", "generation": "string", "session_id": "string", "outbox_id": "string", "wait_for_receipt": "string", "measure_deliverable": "string", "prerequisite_artifact_id": "string", "prerequisite_deliverable_id": "string", "prerequisite_git_evidence_id": "string", "prerequisite_git_path": "string", "review_capture_path": "string"}, "project_id", "task_id", "assignment_id", "generation", "session_id", "outbox_id"), "annotations": map[string]bool{"readOnlyHint": true, "openWorldHint": false}},
			map[string]interface{}{"name": "task_delivery_ack", "description": "Record a bounded observed native receipt for a submitted task directive; this is cooperative same-user evidence, not authentication.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "assignment_id": "string", "generation": "string", "session_id": "string", "outbox_id": "string", "queued_message_id": "string", "receipt_digest": "string", "request_id": "string"}, "project_id", "task_id", "assignment_id", "generation", "session_id", "outbox_id", "queued_message_id", "receipt_digest", "request_id")},
			map[string]interface{}{"name": "task_complete_native_handoff", "description": "Record the exact delivery receipt, checkpoint and worker claim atomically. Omit receipt_digest to derive the cooperative receipt from the exact queue binding. For an INDEPENDENT_REVIEW PASS or FAIL claim with review_text up to 16 KiB, omit digest to have Harness compute SHA-256. For a fresh open-ended Git task, submit COMMITTED_ARTIFACT with UNKNOWN and omit digest. Harness measures candidate files separately. Directory workspaces require review_text on PASS. For ARTIFACT_DIRECTORY, add one line 'deliverable-sha256: ' and the lowercase SHA-256 of the fixed deliverable file. Repeat the same inputs after a lost response. Independent acceptance is separate.", "inputSchema": nativeHandoffSchema(), "annotations": map[string]bool{"readOnlyHint": false, "idempotentHint": true, "openWorldHint": false}},
			map[string]interface{}{"name": "status_get", "description": "Read one task status in the explicitly scoped project.", "inputSchema": objectSchema(map[string]string{"project_id": "string", "task_id": "string"})},
			map[string]interface{}{"name": "task_get", "description": "Read one task status and its exact profile pin, when present, in the explicitly scoped project.", "inputSchema": objectSchema(map[string]string{"project_id": "string", "task_id": "string"})},
			map[string]interface{}{"name": "observation_get", "description": "Read the latest metadata-only hook observation for a registered session and project.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "session_id": "string"}, "project_id", "session_id")},
			map[string]interface{}{"name": "knowledge_query", "description": "Read proposed, provenance-bearing knowledge within the explicitly scoped project.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "terms": "string"}, "project_id", "terms")},
			map[string]interface{}{"name": "task_checkpoint", "description": "Record a bounded checkpoint for a registered assignment.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "assignment_id": "string", "generation": "string", "session_id": "string", "payload": "string"}, "project_id", "task_id", "assignment_id", "generation", "session_id", "payload")},
			map[string]interface{}{"name": "evidence_submit", "description": "Submit a bounded report and return its stored assurance. Reports from native-directed workers have CLAIM assurance.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "assignment_id": "string", "generation": "string", "session_id": "string", "kind": "string", "assurance": "string", "outcome": "string", "digest": "string"}, "project_id", "task_id", "assignment_id", "generation", "session_id", "kind", "assurance", "outcome", "digest")},
			map[string]interface{}{"name": "acceptance_evaluate", "description": "Read the assignment state or commit eligible cooperative acceptance. Native-directed work and protected review require separate verification authority.", "inputSchema": objectSchemaRequired(map[string]string{"project_id": "string", "task_id": "string", "assignment_id": "string", "generation": "string", "session_id": "string", "evidence_id": "string", "commit": "string"}, "project_id", "task_id", "assignment_id", "generation", "session_id", "evidence_id", "commit")},
		}
		if s.Coordinator != nil {
			readTools := available[:0]
			for _, tool := range available {
				if coordinatorReadTool(tool.(map[string]interface{})["name"].(string)) {
					readTools = append(readTools, tool)
				}
			}
			available = readTools
			if s.Coordinator.ProjectID == s.Project {
				for _, tool := range s.coordinatorTools() {
					if s.RequireGrantVersion {
						fields := tool.(map[string]any)
						if fields["name"] != "coordinator_context" {
							schema := fields["inputSchema"].(map[string]any)
							schema["properties"].(map[string]any)["grant_version"] = map[string]any{"type": "integer", "minimum": 1, "description": "Grant version returned by coordinator_context."}
							required, _ := schema["required"].([]string)
							schema["required"] = append(required, "grant_version")
						}
					}
					available = append(available, tool)
				}
			}
		}
		return map[string]interface{}{"tools": available}, nil
	case "tools/call":
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, errors.New("tool call parameters must be an object")
		}
		name := coordinatorCallName(envelope)
		if name == "" {
			return nil, errors.New("tool name is required")
		}
		var arguments map[string]interface{}
		argsRaw := envelope["arguments"]
		if len(argsRaw) == 0 {
			argsRaw = envelope["input"]
		}
		if s.RequireGrantVersion && strings.HasPrefix(name, "coordinator_") && name != "coordinator_context" {
			var fields map[string]json.RawMessage
			var version int
			if json.Unmarshal(argsRaw, &fields) != nil || json.Unmarshal(fields["grant_version"], &version) != nil || (s.Coordinator == nil || version != s.Coordinator.Version) {
				return nil, errors.New("coordinator grant version is required and must match coordinator_context")
			}
			delete(fields, "grant_version")
			argsRaw, _ = json.Marshal(fields)
		}
		if len(argsRaw) > 0 && string(argsRaw) != "null" {
			if err := json.Unmarshal(argsRaw, &arguments); err != nil {
				return nil, errors.New("tool arguments must be an object")
			}
		}
		p := struct {
			Name      string
			Arguments map[string]interface{}
		}{Name: name, Arguments: arguments}
		switch p.Name {
		case "coordinator_rotate_mission", "coordinator_project_resolve", "coordinator_project_briefing", "coordinator_project_history", "coordinator_director_plan", "coordinator_director_briefing", "coordinator_governance", "coordinator_capacity_plan", "coordinator_task_neighborhood", "coordinator_context", "coordinator_integration_candidates", "coordinator_integration_inputs", "coordinator_integration_prepare", "coordinator_integration_check", "coordinator_integration_accept", "coordinator_integration_accept_and_continue", "coordinator_workspace_capture_artifact", "coordinator_initialize", "coordinator_amend_objective", "coordinator_task_admit", "coordinator_set_concurrency",
			"coordinator_task_set_priority", "coordinator_task_block", "coordinator_task_unblock", "coordinator_reconcile", "coordinator_fill_capacity", "coordinator_provision_reviewer", "coordinator_provision_snapshot_reviewer", "coordinator_launch_fresh_reviewer", "coordinator_recover_fresh_execution", "coordinator_settle_capture_review", "coordinator_settle_failed_capture_review", "coordinator_provision_implementation",
			"coordinator_workstreams", "coordinator_workstream_create", "coordinator_workstream_set_hold", "coordinator_worker_status", "coordinator_native_assignments", "coordinator_approval_inbox", "coordinator_retry_prelaunch", "coordinator_provision_workspace_writer", "coordinator_launch_fresh_writer", "coordinator_workspace_prepare", "coordinator_prepare_capture_snapshot", "coordinator_adopt_unassigned_writer", "coordinator_capture_directory_deliverable", "coordinator_read_directory_deliverable",
			"coordinator_teams", "coordinator_team_definition", "coordinator_team_publish", "coordinator_team_publish_reference", "coordinator_team_instantiate", "coordinator_team_set_state", "coordinator_review_artifact", "coordinator_read_committed_artifact", "coordinator_continue_approved_review", "coordinator_review_continuation_status",
			"coordinator_agent_definitions", "coordinator_agent_definition", "coordinator_agent_publish",
			"coordinator_worker_dispatch_hold", "coordinator_set_worker_dispatch_hold", "coordinator_verify_artifact", "coordinator_verify_and_continue", "coordinator_set_mission_paused", "coordinator_mission_complete",
			"coordinator_retire_reviewer", "coordinator_interrupt_reviewer", "coordinator_interrupt_writer", "coordinator_retire_unused_writer", "coordinator_pause_managed_writer_goal", "coordinator_workspace_cleanup_preview", "coordinator_workspace_cleanup", "coordinator_workspace_cleanup_pass", "coordinator_workspace_set_retention", "coordinator_workspace_history", "coordinator_workspace_storage", "coordinator_retire_completed_managed_writer":
			return s.callCoordinatorTool(p.Name, argsRaw)
		}
		if s.Coordinator != nil && !coordinatorReadTool(p.Name) {
			return nil, errors.New("shared worker tools are unavailable on a delegated coordinator connection")
		}
		if p.Name == "project_status" {
			if len(p.Arguments) != 0 {
				return nil, errors.New("project_status takes no arguments")
			}
			snapshot, err := s.Store.ProjectSnapshot(s.Project)
			if err != nil {
				return nil, err
			}
			snapshot.RedactSessionBindings()
			activationMode := "UNKNOWN"
			scheduler := activation.SchedulerObservation{RecordedCheck: "UNKNOWN", Registration: "UNKNOWN", AutonomousContinuation: "UNKNOWN"}
			if s.ProjectRuntime != nil {
				activationMode, scheduler = s.ProjectRuntime()
			}
			view := struct {
				store.ProjectSnapshot
				ActivationMode string                          `json:"activation_mode"`
				Scheduler      activation.SchedulerObservation `json:"scheduler"`
			}{snapshot, activationMode, scheduler}
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(view)}}, "isError": false}, nil
		}
		if p.Name != "mission_continue" && p.Name != "session_register" && p.Name != "reconcile_get" && p.Name != "task_claim" && p.Name != "task_writer_heartbeat" && p.Name != "task_delivery_status" && p.Name != "task_delivery_ack" && p.Name != "task_complete_native_handoff" && p.Name != "status_get" && p.Name != "task_get" && p.Name != "observation_get" && p.Name != "knowledge_query" && p.Name != "task_checkpoint" && p.Name != "evidence_submit" && p.Name != "acceptance_evaluate" {
			return nil, errors.New("tool is not available")
		}
		if err := validateArguments(p.Name, p.Arguments); err != nil {
			return nil, err
		}
		project, _ := p.Arguments["project_id"].(string)
		taskID, _ := p.Arguments["task_id"].(string)
		sessionID, _ := p.Arguments["session_id"].(string)
		if p.Name == "mission_continue" {
			requestID, _ := p.Arguments["request_id"].(string)
			missionID, _ := p.Arguments["mission_id"].(string)
			if owned, err := s.Store.OwnsDispatchBatchSlot(project, missionID, requestID); err != nil || owned {
				return nil, errors.New("capacity slot IDs are reserved to the owning batch")
			}
			if project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			if err := s.Store.RequireEnrolledRole(project, sessionID, core.RoleCoordinator); err != nil {
				return nil, err
			}
			result, err := s.Store.ContinueMission(project, missionID, requestID)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
		}
		if p.Name == "session_register" {
			if project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			role, _ := p.Arguments["role"].(string)
			status, storedRole, err := s.Store.RegisterProvisionalSession(sessionID, project, role)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(map[string]interface{}{"project_id": project, "session_id": sessionID, "role": storedRole, "status": status, "trusted": status == core.SessionEnrolled})
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": string(b)}}, "isError": false}, nil
		}
		if p.Name == "reconcile_get" {
			if project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			limitText, _ := p.Arguments["limit"].(string)
			limit, err := strconv.Atoi(limitText)
			if err != nil || limit < 1 || limit > 10 {
				return nil, errors.New("limit must be between 1 and 10")
			}
			tasks, err := s.Store.ReadyTasksForSession(project, sessionID, limit)
			if err != nil {
				return nil, err
			}
			role, err := s.Store.SessionRole(project, sessionID)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(map[string]interface{}{"project_id": project, "session_id": sessionID, "session_role": role, "tasks": tasks, "read_only": true})
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": string(b)}}, "isError": false}, nil
		}
		if p.Name == "task_claim" {
			if project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			expectedText, _ := p.Arguments["expected_version"].(string)
			expected, err := strconv.Atoi(expectedText)
			if err != nil || expected < 1 {
				return nil, errors.New("expected_version must be a positive integer")
			}
			requestID, _ := p.Arguments["request_id"].(string)
			writer := s.writerIdentity()
			var assignment core.Assignment
			if writer == nil {
				assignment, err = s.Store.ClaimIdempotentForProject(taskID, project, sessionID, expected, requestID)
			} else {
				assignment, err = s.Store.ClaimIdempotentForProjectWithWriter(taskID, project, sessionID, expected, requestID, *writer)
			}
			if err != nil {
				return nil, err
			}
			result := map[string]interface{}{"project_id": project, "task_id": taskID, "assignment_id": assignment.ID, "session_id": sessionID, "generation": assignment.Generation, "state": assignment.State}
			definition, err := s.Store.CooperativeAgentDefinition(project, assignment)
			if err != nil {
				result["agent_definition_status"] = "UNAVAILABLE"
			} else if definition != nil {
				result["agent_definition"] = definition
			}
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
		}
		if p.Name == "task_writer_heartbeat" {
			if project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			assignmentID, _ := p.Arguments["assignment_id"].(string)
			generationText, _ := p.Arguments["generation"].(string)
			generation, err := strconv.Atoi(generationText)
			if err != nil || generation < 1 {
				return nil, errors.New("generation must be a positive integer")
			}
			writer := s.writerIdentity()
			if writer == nil {
				return nil, errors.New("MCP runtime writer identity is unavailable")
			}
			result, err := s.Store.TouchAssignmentWriter(project, taskID, assignmentID, generation, sessionID, *writer)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
		}
		if p.Name == "task_delivery_ack" || p.Name == "task_delivery_status" || p.Name == "task_complete_native_handoff" {
			if project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			assignmentID, _ := p.Arguments["assignment_id"].(string)
			generationText, _ := p.Arguments["generation"].(string)
			generation, err := strconv.Atoi(generationText)
			if err != nil || generation < 1 {
				return nil, errors.New("generation must be a positive integer")
			}
			outboxID, _ := p.Arguments["outbox_id"].(string)
			if p.Name == "task_delivery_status" {
				assignment := core.Assignment{TaskID: taskID, ID: assignmentID, Generation: generation, SessionID: sessionID}
				if choice, supplied := p.Arguments["wait_for_receipt"]; supplied {
					for _, selector := range []string{"measure_deliverable", "prerequisite_artifact_id", "prerequisite_deliverable_id", "prerequisite_git_evidence_id", "prerequisite_git_path", "review_capture_path"} {
						if _, together := p.Arguments[selector]; together {
							return nil, errors.New("receipt wait cannot select other delivery data")
						}
					}
					if choice != "true" {
						return nil, errors.New("wait_for_receipt must be the string true")
					}
					result, err := s.Store.AwaitFreshDirectiveReceipt(project, assignment, outboxID, store.MaxFreshReceiptWait)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
				}
				if choice, supplied := p.Arguments["measure_deliverable"]; supplied {
					for _, selector := range []string{"prerequisite_git_evidence_id", "prerequisite_artifact_id", "prerequisite_deliverable_id", "review_capture_path"} {
						if _, together := p.Arguments[selector]; together {
							return nil, errors.New("deliverable measurement cannot select a prerequisite")
						}
					}
					if choice != "true" {
						return nil, errors.New("measure_deliverable must be the string true")
					}
					result, err := s.Store.MeasureWorkerDirectoryDeliverable(project, assignment, outboxID, s.MeasureWorkerDeliverable)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
				}
				if path, supplied := p.Arguments["review_capture_path"].(string); supplied {
					for _, selector := range []string{"prerequisite_git_evidence_id", "prerequisite_git_path", "prerequisite_artifact_id", "prerequisite_deliverable_id"} {
						if _, together := p.Arguments[selector]; together {
							return nil, errors.New("choose exactly one review capture or prerequisite input")
						}
					}
					result, err := s.Store.ReadReviewCapture(project, assignment, outboxID, path, s.ReadCommittedPrerequisite)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
				}
				if evidence, supplied := p.Arguments["prerequisite_git_evidence_id"].(string); supplied {
					_, report := p.Arguments["prerequisite_artifact_id"]
					_, file := p.Arguments["prerequisite_deliverable_id"]
					if report || file {
						return nil, errors.New("choose exactly one prerequisite input")
					}
					path, _ := p.Arguments["prerequisite_git_path"].(string)
					result, err := s.Store.ReadCommittedPrerequisite(project, assignment, outboxID, evidence, path, s.ReadCommittedPrerequisite)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
				}
				if id, supplied := p.Arguments["prerequisite_deliverable_id"].(string); supplied {
					if _, together := p.Arguments["prerequisite_artifact_id"]; together || strings.TrimSpace(id) == "" {
						return nil, errors.New("choose exactly one prerequisite deliverable or report")
					}
					result, err := s.Store.ReadSharedDirectoryDeliverable(project, assignment, outboxID, id)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
				}
				if artifact, supplied := p.Arguments["prerequisite_artifact_id"].(string); supplied {
					if s.ReviewArtifactRoot == nil || strings.TrimSpace(artifact) == "" {
						return nil, errors.New("prerequisite artifact read requires an installed project and exact artifact ID")
					}
					result, err := s.Store.ReadSharedReviewArtifact(project, assignment, outboxID, artifact, s.ReviewArtifactRoot)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
				}
				result, err := s.Store.DirectiveStatusForWorker(project, assignment, outboxID)
				if err != nil {
					return nil, err
				}
				return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
			}
			queuedMessageID, _ := p.Arguments["queued_message_id"].(string)
			receiptDigest, _ := p.Arguments["receipt_digest"].(string)
			if p.Name == "task_complete_native_handoff" {
				arg := func(key string) string { return p.Arguments[key].(string) }
				reviewText, _ := p.Arguments["review_text"].(string)
				digest, _ := p.Arguments["digest"].(string)
				result, err := s.Store.CompleteNativeHandoff(store.NativeHandoff{
					ProjectID: project, Assignment: core.Assignment{TaskID: taskID, ID: assignmentID, Generation: generation, SessionID: sessionID},
					OutboxID: outboxID, QueueID: queuedMessageID, Receipt: receiptDigest,
					Payload: arg("payload"), Kind: arg("kind"), Outcome: arg("outcome"), Digest: digest, ReviewText: reviewText,
				})
				if err != nil {
					return nil, err
				}
				return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
			}
			requestID, _ := p.Arguments["request_id"].(string)
			result, err := s.Store.AcknowledgeDirectiveDelivery(project, taskID, assignmentID, generation, sessionID, outboxID, queuedMessageID, receiptDigest, requestID)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(result)}}, "isError": false}, nil
		}
		if p.Name == "task_checkpoint" || p.Name == "evidence_submit" || p.Name == "acceptance_evaluate" {
			if project == "" || project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			assignmentID, _ := p.Arguments["assignment_id"].(string)
			generationText, _ := p.Arguments["generation"].(string)
			generation, err := strconv.Atoi(generationText)
			if err != nil || generation < 1 {
				return nil, errors.New("generation must be a positive integer")
			}
			assignment := core.Assignment{TaskID: taskID, ID: assignmentID, Generation: generation, SessionID: sessionID}
			if p.Name == "task_checkpoint" {
				payload, _ := p.Arguments["payload"].(string)
				id, err := s.Store.CheckpointForSession(project, assignment, payload)
				if err != nil {
					return nil, err
				}
				return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(map[string]string{"checkpoint_id": id, "task_id": taskID, "assignment_id": assignmentID, "generation": generationText})}}, "isError": false}, nil
			}
			if p.Name == "acceptance_evaluate" {
				evidenceID, _ := p.Arguments["evidence_id"].(string)
				commit, _ := p.Arguments["commit"].(string)
				if commit != "true" {
					state, err := s.Store.AssignmentTaskState(project, assignment)
					if err != nil {
						return nil, err
					}
					return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(map[string]string{"task_id": taskID, "state": state, "disposition": "NOT_COMMITTED"})}}, "isError": false}, nil
				}
				if err := s.Store.AcceptForSession(project, assignment, evidenceID); err != nil {
					return nil, err
				}
				return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(map[string]string{"task_id": taskID, "state": "ACCEPTED", "evidence_id": evidenceID})}}, "isError": false}, nil
			}
			kind, _ := p.Arguments["kind"].(string)
			assurance, _ := p.Arguments["assurance"].(string)
			outcome, _ := p.Arguments["outcome"].(string)
			digest, _ := p.Arguments["digest"].(string)
			id, storedAssurance, err := s.Store.SubmitWorkerEvidence(project, assignment, kind, assurance, outcome, digest)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": store.Marshal(map[string]string{"evidence_id": id, "task_id": taskID, "assignment_id": assignmentID, "generation": generationText, "assurance": storedAssurance})}}, "isError": false}, nil
		}
		if p.Name == "knowledge_query" {
			if strings.TrimSpace(project) == "" || project != s.Project {
				return nil, errors.New("project_id must match the configured project")
			}
			terms, _ := p.Arguments["terms"].(string)
			knowledge, err := s.Store.QueryKnowledge(project, terms, 50)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(knowledge)
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": string(b)}}, "isError": false}, nil
		}
		if p.Name == "observation_get" {
			if strings.TrimSpace(project) == "" || project != s.Project || strings.TrimSpace(sessionID) == "" {
				return nil, errors.New("project_id must match the configured project and session_id is required")
			}
			observation, err := s.Store.LatestObservation(sessionID, project)
			if err != nil {
				return nil, err
			}
			b, _ := json.Marshal(observation)
			return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": string(b)}}, "isError": false}, nil
		}
		if strings.TrimSpace(project) == "" || project != s.Project || strings.TrimSpace(taskID) == "" {
			return nil, errors.New("project_id must match the configured project and task_id is required")
		}
		status, err := s.Store.StatusForProject(taskID, project)
		if err != nil {
			return nil, errors.New("task not found")
		}
		b, _ := json.Marshal(status)
		return map[string]interface{}{"content": []interface{}{map[string]interface{}{"type": "text", "text": string(b)}}, "isError": false}, nil
	default:
		return nil, errors.New("method not found")
	}
}

func firstString(fields map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		var value string
		if raw, ok := fields[key]; ok && json.Unmarshal(raw, &value) == nil {
			return value
		}
	}
	return ""
}

func validateArguments(tool string, args map[string]interface{}) error {
	if args == nil {
		return errors.New("arguments are required")
	}
	required := map[string]bool{"project_id": true}
	allowed := map[string]bool{"project_id": true}
	if tool == "mission_continue" {
		for _, key := range []string{"mission_id", "request_id", "session_id"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "session_register" {
		for _, key := range []string{"session_id", "role"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "reconcile_get" {
		for _, key := range []string{"session_id", "limit"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "task_claim" {
		for _, key := range []string{"task_id", "session_id", "expected_version", "request_id"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "task_writer_heartbeat" {
		for _, key := range []string{"task_id", "assignment_id", "generation", "session_id"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "task_complete_native_handoff" {
		allowed["review_text"] = true
		allowed["digest"] = true
		allowed["receipt_digest"] = true
		if (args["review_text"] == nil || args["review_text"] == "") &&
			!(args["kind"] == store.CommittedArtifactGate && args["outcome"] == "UNKNOWN") {
			required["digest"] = true
		}
		for _, key := range nativeHandoffFields {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "task_delivery_ack" || tool == "task_delivery_status" {
		fields := []string{"task_id", "assignment_id", "generation", "session_id", "outbox_id"}
		if tool == "task_delivery_ack" {
			fields = append(fields, "queued_message_id", "receipt_digest", "request_id")
		} else {
			allowed["wait_for_receipt"] = true
			allowed["measure_deliverable"] = true
			allowed["prerequisite_artifact_id"] = true
			allowed["prerequisite_deliverable_id"] = true
			allowed["prerequisite_git_evidence_id"] = true
			allowed["prerequisite_git_path"] = true
			allowed["review_capture_path"] = true
			if _, selectsPath := args["prerequisite_git_path"]; selectsPath {
				required["prerequisite_git_evidence_id"] = true
			}
		}
		for _, key := range fields {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "task_checkpoint" {
		for _, key := range []string{"task_id", "assignment_id", "generation", "session_id", "payload"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "evidence_submit" {
		for _, key := range []string{"task_id", "assignment_id", "generation", "session_id", "kind", "assurance", "outcome", "digest"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "acceptance_evaluate" {
		for _, key := range []string{"task_id", "assignment_id", "generation", "session_id", "evidence_id", "commit"} {
			required[key] = true
			allowed[key] = true
		}
	} else if tool == "observation_get" {
		required["session_id"] = true
		allowed["session_id"] = true
	} else if tool == "knowledge_query" {
		required["terms"] = true
		allowed["terms"] = true
	} else {
		required["task_id"] = true
		allowed["task_id"] = true
	}
	for key := range args {
		if !allowed[key] {
			return errors.New("unknown tool argument")
		}
		if _, ok := args[key].(string); !ok {
			return errors.New("tool arguments must be strings")
		}
	}
	for key := range required {
		value, ok := args[key].(string)
		if !ok || strings.TrimSpace(value) == "" {
			return errors.New("required tool argument is empty")
		}
	}
	return nil
}

func objectSchema(properties map[string]string) map[string]interface{} {
	return objectSchemaRequired(properties, "project_id", "task_id")
}

var nativeHandoffFields = []string{"project_id", "task_id", "assignment_id", "generation", "session_id", "outbox_id",
	"queued_message_id", "payload", "kind", "outcome"}

func nativeHandoffSchema() map[string]interface{} {
	fields := make(map[string]string, len(nativeHandoffFields)+3)
	for _, key := range nativeHandoffFields {
		fields[key] = "string"
	}
	fields["review_text"] = "string"
	fields["digest"] = "string"
	fields["receipt_digest"] = "string"
	return objectSchemaRequired(fields, nativeHandoffFields...)
}

func objectSchemaRequired(properties map[string]string, required ...string) map[string]interface{} {
	props := map[string]interface{}{}
	for k, v := range properties {
		props[k] = map[string]string{"type": v}
	}
	schema := map[string]interface{}{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func rawID(raw json.RawMessage) interface{} {
	var v interface{}
	if json.Unmarshal(raw, &v) == nil {
		return v
	}
	return nil
}

func validID(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	var value interface{}
	if json.Unmarshal(raw, &value) != nil {
		return false
	}
	switch value.(type) {
	case string, float64:
		return true
	default:
		return false
	}
}

func rpcError(code int, message string) map[string]interface{} {
	return map[string]interface{}{"code": code, "message": message}
}
