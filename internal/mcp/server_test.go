package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/observe"
	"agent-harness/internal/store"
)

func TestServeReadOnlyScopedTools(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	demo, err := s.DemoForProject("lab")
	if err != nil {
		t.Fatal(err)
	}
	taskID := demo["task_id"].(string)
	input := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}
{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"status_get","arguments":{"project_id":"lab","task_id":"` + taskID + `"}}}
{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"status_get","arguments":{"project_id":"other","task_id":"` + taskID + `"}}}
`
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), `"jsonrpc":"2.0"`); got != 4 {
		t.Fatalf("responses=%d output=%s", got, out.String())
	}
	if !strings.Contains(out.String(), `"isError":false`) || !strings.Contains(out.String(), `"code":-32602`) {
		t.Fatalf("expected success and scoped denial: %s", out.String())
	}
	var catalog struct {
		Result struct {
			Tools []struct {
				Name        string
				Annotations map[string]bool
			}
		}
	}
	if err := json.Unmarshal([]byte(strings.Split(out.String(), "\n")[1]), &catalog); err != nil {
		t.Fatal(err)
	}
	annotations := map[string]map[string]bool{}
	for _, tool := range catalog.Result.Tools {
		annotations[tool.Name] = tool.Annotations
	}
	if !annotations["task_delivery_status"]["readOnlyHint"] {
		t.Fatal("delivery read did not advertise its read-only behavior")
	}
	if flags := annotations["task_complete_native_handoff"]; flags["readOnlyHint"] || !flags["idempotentHint"] {
		t.Fatal("handoff did not advertise idempotent mutation")
	}
}

func TestMissionContinueIsExposedAndScoped(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	m := core.Mission{ProjectID: "lab", MissionID: core.NewID(), Objective: "mission", Authority: "fixture", PolicyVersion: 1}
	task := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "task", RequiredGate: "G", RequiredRole: core.RoleCoordinator, Version: 1}
	if err := s.Admit(m, task); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("coord", "lab", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"mission_continue","arguments":{"project_id":"lab","mission_id":"` + m.MissionID + `","request_id":"mcp-continue-1","session_id":"coord"}}}`
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `DISPATCH`) || strings.Contains(out.String(), `"isError":true`) {
		t.Fatalf("unexpected mission continuation response: %s", out.String())
	}
	wrong := strings.Replace(request, `"project_id":"lab"`, `"project_id":"other"`, 1)
	out.Reset()
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(wrong+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"code":-32602`) {
		t.Fatalf("cross-project mission continuation was accepted: %s", out.String())
	}
	unenrolled := strings.Replace(request, `"session_id":"coord"`, `"session_id":"not-enrolled"`, 1)
	out.Reset()
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(unenrolled+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"code":-32602`) {
		t.Fatalf("unenrolled mission continuation was accepted: %s", out.String())
	}
}

func TestServeRejectsOversizeLine(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(strings.Repeat("x", MaxMessageBytes+1)+"\n"), &out); err == nil {
		t.Fatal("expected scanner size error")
	}
}

func TestObservationGetIsScoped(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("native-session", "lab"); err != nil {
		t.Fatal(err)
	}
	input := `{"schema_version":1,"instance_id":"native","project_id":"lab","session_id":"native-session","event_name":"UserPromptSubmit","received_at":"2026-12-07T00:00:00Z","dedupe_key":"d","redaction_status":"metadata_only","coverage":"observed_metadata_only","payload_sha256":"x","payload_bytes":2}`
	var event observe.Event
	if err := json.Unmarshal([]byte(input), &event); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordObservation(event); err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"observation_get","arguments":{"project_id":"lab","session_id":"native-session"}}}`
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `observation_id`) || strings.Contains(out.String(), `"isError":true`) {
		t.Fatalf("unexpected response: %s", out.String())
	}
}

func TestServeRejectsUnknownToolArgument(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"status_get","arguments":{"project_id":"lab","task_id":"x","extra":"nope"}}}`
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"code":-32602`) {
		t.Fatalf("unknown argument was accepted: %s", out.String())
	}
}

func TestServeAcceptsNamespacedToolCallAlias(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	demo, err := s.DemoForProject("lab")
	if err != nil {
		t.Fatal(err)
	}
	taskID := demo["task_id"].(string)
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"tool":"agent_harness/status_get","arguments":{"project_id":"lab","task_id":"` + taskID + `"}}}`
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `"code":-32602`) || !strings.Contains(out.String(), `"isError":false`) {
		t.Fatalf("namespaced alias was rejected: %s", out.String())
	}
}

func TestServeCheckpointAndEvidenceUseAssignmentFence(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("native-session", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, assignment, err := s.CreateCanary("lab", "native-session")
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_checkpoint","arguments":{"project_id":"lab","task_id":"` + task.ID + `","assignment_id":"` + assignment.ID + `","generation":"1","session_id":"native-session","payload":"{\"progress\":\"complete\"}"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"evidence_submit","arguments":{"project_id":"lab","task_id":"` + task.ID + `","assignment_id":"` + assignment.ID + `","generation":"1","session_id":"native-session","kind":"CANARY","assurance":"OBSERVED","outcome":"PASS","digest":"sha256:canary"}}}` + "\n"
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), `"isError":false`) != 2 || !strings.Contains(out.String(), "checkpoint_id") || !strings.Contains(out.String(), "evidence_id") {
		t.Fatalf("checkpoint/evidence mutation failed: %s", out.String())
	}
}

func TestServeTaskDeliveryAcknowledgment(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("acquisition", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("lab", "bounded delivery", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	a, outboxID, _, err := s.ClaimAndQueueTaskDirective(task.ID, "acquisition", "lab", 1, "mcp-delivery")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetOutboxSubmittedUnknown(outboxID, "queued-1"); err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_delivery_ack","arguments":{"project_id":"lab","task_id":"` + task.ID + `","assignment_id":"` + a.ID + `","generation":"1","session_id":"acquisition","outbox_id":"` + outboxID + `","queued_message_id":"queued-1","receipt_digest":"sha256:receipt","request_id":"receipt-1"}}}` + "\n"
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), `"isError":true`) || !strings.Contains(out.String(), `DELIVERED`) {
		t.Fatalf("delivery acknowledgment failed: %s", out.String())
	}
}

func TestServeReconcileGetAndTaskClaimAreScoped(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("native-session", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("lab", "bounded MCP implementation", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"reconcile_get","arguments":{"project_id":"lab","session_id":"native-session","limit":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_claim","arguments":{"project_id":"lab","task_id":"` + task.ID + `","session_id":"native-session","expected_version":"1","request_id":"mcp-reconcile-1"}}}` + "\n"
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), `isError`) != 2 || !strings.Contains(out.String(), task.ID) || !strings.Contains(out.String(), `assignment_id`) {
		t.Fatalf("reconcile/claim failed: %s", out.String())
	}
	status, err := s.StatusForProject(task.ID, "lab")
	if err != nil || status["state"] != core.Assigned {
		t.Fatalf("task was not claimed: %#v %v", status, err)
	}
}

func TestServeTaskClaimRecordsAndHeartbeatsRuntimeWriter(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProjectRole("native-session", "lab", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTaskForRole("lab", "writer heartbeat", "IMPLEMENTATION", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_claim","arguments":{"project_id":"lab","task_id":"` + task.ID + `","session_id":"native-session","expected_version":"1","request_id":"writer-claim"}}}` + "\n"
	request += `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_writer_heartbeat","arguments":{"project_id":"lab","task_id":"` + task.ID + `","assignment_id":"` + "REPLACE" + `","generation":"1","session_id":"native-session"}}}` + "\n"
	// The first response supplies the assignment ID; issue the heartbeat as a
	// second bounded MCP exchange against the same runtime identity.
	var claimOut strings.Builder
	server := &Server{Store: s, Project: "lab", RuntimeID: "runtime-test", ProcessID: 4321, ProcessStartedAt: "2026-12-08T00:00:00Z"}
	if err := server.Serve(strings.NewReader(request[:strings.Index(request, `{"jsonrpc":"2.0","id":2`)]), &claimOut); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(claimOut.String())), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Result.Content) != 1 {
		t.Fatalf("claim response missing content: %s", claimOut.String())
	}
	var claim struct {
		AssignmentID string `json:"assignment_id"`
	}
	if err := json.Unmarshal([]byte(envelope.Result.Content[0].Text), &claim); err != nil || claim.AssignmentID == "" {
		t.Fatalf("claim response missing assignment: %s %v", envelope.Result.Content[0].Text, err)
	}
	heartbeat := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_writer_heartbeat","arguments":{"project_id":"lab","task_id":"` + task.ID + `","assignment_id":"` + claim.AssignmentID + `","generation":"1","session_id":"native-session"}}}` + "\n"
	var heartbeatOut strings.Builder
	if err := server.Serve(strings.NewReader(heartbeat), &heartbeatOut); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(heartbeatOut.String(), `"isError":true`) || !strings.Contains(heartbeatOut.String(), `OBSERVED_RUNTIME`) {
		t.Fatalf("runtime heartbeat failed: %s", heartbeatOut.String())
	}
}

func TestServeRoleFencesClaimAndReconcile(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProjectRole("implementation", "lab", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("reviewer", "lab", core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTaskForRole("lab", "implement fixture", "IMPLEMENTATION", core.RoleImplementation)
	if err != nil {
		t.Fatal(err)
	}
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"reconcile_get","arguments":{"project_id":"lab","session_id":"reviewer","limit":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"task_claim","arguments":{"project_id":"lab","task_id":"` + task.ID + `","session_id":"reviewer","expected_version":"1","request_id":"role-mismatch"}}}` + "\n"
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `session_role`) || !strings.Contains(out.String(), `cannot claim task requiring`) {
		t.Fatalf("role fence missing: %s", out.String())
	}
}

func TestServeAllowsProvisionalSessionRegistration(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"session_register","arguments":{"project_id":"lab","session_id":"fresh-worker","role":"implementation"}}}` + "\n"
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "PROVISIONAL") || !strings.Contains(out.String(), "trusted") || !strings.Contains(out.String(), "false") {
		t.Fatalf("provisional registration missing: %s", out.String())
	}
	role, err := s.SessionRole("lab", "fresh-worker")
	if err != nil || role != core.RoleImplementation {
		t.Fatalf("registration not persisted: %q %v", role, err)
	}
}

func TestServeTaskClaimRejectsTaskOutsideConfiguredProject(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("other-session", "other"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("other", "cross-project claim", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_claim","arguments":{"project_id":"lab","task_id":"` + task.ID + `","session_id":"other-session","expected_version":"1","request_id":"cross-project-claim"}}}` + "\n"
	var out strings.Builder
	if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `task project does not match configured project`) {
		t.Fatalf("cross-project claim was not rejected: %s", out.String())
	}
	status, err := s.StatusForProject(task.ID, "other")
	if err != nil || status["state"] != core.Ready {
		t.Fatalf("cross-project claim changed task: %#v %v", status, err)
	}
}

func TestServeRejectsTrailingDataAndInvalidID(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	for _, request := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}} trailing`,
		`{"jsonrpc":"2.0","id":true,"method":"tools/list","params":{}}`,
	} {
		var out strings.Builder
		if err := (&Server{Store: s, Project: "lab"}).Serve(strings.NewReader(request+"\n"), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"code":-32600`) {
			t.Fatalf("invalid framing/id accepted: %s", out.String())
		}
	}
}

func TestAssignmentMutationsRequireProjectAndLiveEnrollment(t *testing.T) {
	for _, scenario := range []string{"foreign project", "retired session"} {
		t.Run(scenario, func(t *testing.T) {
			s := newTestStore(t)
			defer s.Close()
			project := "lab"
			if scenario == "foreign project" {
				project = "other"
			}
			if err := s.EnrollSessionForProject("worker", project); err != nil {
				t.Fatal(err)
			}
			_, task, assignment, err := s.CreateCanary(project, "worker")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "retired session" {
				if err := s.RetireSession(project, "worker"); err != nil {
					t.Fatal(err)
				}
			}
			server := &Server{Store: s, Project: "lab"}
			rejected := func(name string, fields map[string]string) {
				t.Helper()
				fields["project_id"] = "lab"
				fields["task_id"] = task.ID
				fields["assignment_id"] = assignment.ID
				fields["generation"] = "1"
				fields["session_id"] = "worker"
				var output strings.Builder
				params := store.Marshal(map[string]any{"name": name, "arguments": fields})
				request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + params + "}\n"
				if err := server.Serve(strings.NewReader(request), &output); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(output.String(), `"error":`) {
					t.Errorf("%s accepted an unauthorized binding: %s", name, output.String())
				}
			}
			rejected("task_checkpoint", map[string]string{"payload": "{}"})
			if status, err := s.StatusForProject(task.ID, project); err != nil || status["state"] != core.Assigned {
				t.Fatalf("rejected checkpoint changed task: %v, %v", status, err)
			}
			if _, err := s.Checkpoint(assignment, "{}"); err != nil {
				t.Fatal(err)
			}
			rejected("evidence_submit", map[string]string{"kind": "CANARY", "assurance": "OBSERVED", "outcome": "PASS", "digest": "sha256:canary"})
			evidence, err := s.SubmitEvidence(assignment, "CANARY", "OBSERVED", "sha256:canary")
			if err != nil {
				t.Fatal(err)
			}
			for _, commit := range []string{"false", "true"} {
				rejected("acceptance_evaluate", map[string]string{"evidence_id": evidence, "commit": commit})
			}
			if status, err := s.StatusForProject(task.ID, project); err != nil || status["state"] != core.Verifying {
				t.Fatalf("rejected acceptance changed task: %v, %v", status, err)
			}
		})
	}
}

func TestToolCallWithoutRequestIDDoesNotMutate(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("lab", "bounded task", "CANARY")
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{Store: s, Project: "lab"}
	for _, id := range []string{"", `"id":null,`} {
		req := `{"jsonrpc":"2.0",` + id + `"method":"tools/call","params":{"name":"task_claim","arguments":{"project_id":"lab","task_id":"` + task.ID + `","session_id":"coordinator","expected_version":"1","request_id":"no-response"}}}`
		var output strings.Builder
		if err := server.Serve(strings.NewReader(req+"\n"), &output); err != nil {
			t.Fatal(err)
		}
		if status, err := s.StatusForProject(task.ID, "lab"); err != nil || status["state"] != core.Ready {
			t.Fatalf("invalid request ID changed task: %v, %v", status, err)
		}
	}
}

func TestProjectStatusDiscoversConfiguredProjectWithoutIDs(t *testing.T) {
	s := newTestStore(t)
	defer s.Close()
	if err := s.EnrollSessionForProject("sensitive-session-binding", "lab"); err != nil {
		t.Fatal(err)
	}
	_, task, err := s.AdmitProjectTask("lab", "local objective", "IMPLEMENTATION")
	if err != nil {
		t.Fatal(err)
	}
	assignment, err := s.Claim(task.ID, "sensitive-session-binding", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AdmitProjectTask("other", "foreign objective", "IMPLEMENTATION"); err != nil {
		t.Fatal(err)
	}
	server := &Server{Store: s, Project: "lab"}
	requests := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"project_status","arguments":{}}}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"project_status","arguments":{"project_id":"other"}}}
`
	var result strings.Builder
	if err := server.Serve(strings.NewReader(requests), &result); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(result.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"name":"project_status"`) ||
		!strings.Contains(lines[1], "local objective") || strings.Contains(lines[1], "foreign objective") ||
		!strings.Contains(lines[1], task.ID) || strings.Contains(lines[1], assignment.ID) ||
		strings.Contains(lines[1], "sensitive-session-binding") ||
		!strings.Contains(lines[2], "takes no arguments") {
		t.Fatalf("unexpected project discovery result: %s", result.String())
	}
}

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir() + "\\mcp.db")
	if err != nil {
		t.Fatal(err)
	}
	return s
}
