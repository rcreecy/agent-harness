package mcp

import (
	"encoding/json"
	"strings"
	"testing"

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

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.TempDir() + "\\mcp.db")
	if err != nil {
		t.Fatal(err)
	}
	return s
}
