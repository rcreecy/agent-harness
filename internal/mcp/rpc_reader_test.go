package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
)

func TestMCPBriefingCancellationPreservesOriginalAssignment(t *testing.T) {
	for _, tool := range []string{"coordinator_director_briefing", "coordinator_project_briefing"} {
		t.Run(tool, func(t *testing.T) {
			db := newTestStore(t)
			defer db.Close()
			mission, task, err := db.AdmitCommittedArtifactTask("lab", "", "Edit scoped artifact", core.RoleImplementation, "first.go", strings.Repeat("a", 64), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
				t.Fatal(err)
			}
			if err := db.EnrollSessionForProjectRole("writer", "lab", core.RoleImplementation); err != nil {
				t.Fatal(err)
			}
			grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 1)
			if err != nil {
				t.Fatal(err)
			}
			assignment, outbox, _, err := db.ClaimAndQueueTaskDirective(task.ID, "writer", "lab", task.Version, "original")
			if err != nil {
				t.Fatal(err)
			}
			ready, err := db.CoordinatorAdmitTask(grant, "ready-peer", "Independent ready task", "TEST", core.RoleImplementation, nil)
			if err != nil {
				t.Fatal(err)
			}
			before := directorFixtureRows(t, db)
			observed, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			defer close(release)
			calls := 0
			s := &Server{Store: db, Project: "lab", Coordinator: &grant, InspectNativeAssignments: func(ctx context.Context) (activation.NativeAssignmentInventory, error) {
				calls++
				if calls == 1 {
					close(observed)
					select {
					case <-ctx.Done():
						close(cancelled)
						return activation.NativeAssignmentInventory{}, ctx.Err()
					case <-release:
						return activation.NativeAssignmentInventory{}, nil
					}
				}
				return activation.NativeAssignmentInventory{}, nil
			}}
			in, client := io.Pipe()
			defer client.Close()
			defer in.Close()
			var output bytes.Buffer
			done := make(chan error, 1)
			go func() { done <- s.Serve(in, &output) }()
			send := func(line string) {
				t.Helper()
				if _, err := io.WriteString(client, line+"\n"); err != nil {
					t.Fatal(err)
				}
			}
			send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, tool))
			select {
			case <-observed:
			case <-time.After(5 * time.Second):
				t.Fatal("live observation did not start")
			}
			send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"1"}}`)
			send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1,"unexpected":true}}`)
			// Two reads and a duplicate mutation are queued behind the original observation.
			send(fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, tool))
			send(fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, tool))
			send(fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"coordinator_task_set_priority","arguments":{"task_id":%q,"expected_version":%d,"priority":5}}}`, ready.ID, ready.Version))
			send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`)
			select {
			case <-cancelled:
			case <-time.After(5 * time.Second):
				t.Fatal("transport cancellation did not reach the observation")
			}
			if err := client.Close(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("next status read did not complete")
			}
			var reply struct {
				ID     int
				Result json.RawMessage
				Error  json.RawMessage
			}
			dec := json.NewDecoder(&output)
			for id := 2; id <= 3; id++ {
				reply.ID, reply.Result, reply.Error = 0, nil, nil
				if err := dec.Decode(&reply); err != nil || reply.ID != id || len(reply.Result) == 0 || len(reply.Error) > 0 {
					t.Fatalf("expected follow-up %d: %+v %v", id, reply, err)
				}
			}
			reply.ID, reply.Result, reply.Error = 0, nil, nil
			if err := dec.Decode(&reply); err != nil || reply.ID != 0 || !bytes.Contains(reply.Error, []byte("duplicate active request id")) {
				t.Fatalf("duplicate mutation was not rejected: %+v %v", reply, err)
			}
			if err := dec.Decode(&reply); err != io.EOF {
				t.Fatalf("unexpected additional response: %+v %v", reply, err)
			}
			if calls != 3 || before != directorFixtureRows(t, db) {
				t.Fatal("cancel altered durable state or blocked follow-up observation")
			}
			state, err := db.AssignmentTaskState("lab", assignment)
			if err != nil || state != core.Assigned || outbox == "" {
				t.Fatalf("original assignment lost: %s %v", state, err)
			}
		})
	}
}

func TestMCPDoesNotCancelMutations(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	mission, task, err := db.AdmitProjectTask("lab", "Ready task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	delegate := &Server{Store: db, Project: "lab", Coordinator: &grant}
	entered, release := make(chan struct{}), make(chan struct{})
	s := &Server{RefreshCoordinator: func(method, tool string) (*Server, func() error, error) {
		if tool == "coordinator_task_set_priority" {
			close(entered)
			<-release
		}
		return delegate, nil, nil
	}}
	in, client := io.Pipe()
	defer in.Close()
	defer client.Close()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- s.Serve(in, &output) }()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	req := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"coordinator_task_set_priority","arguments":{"task_id":%q,"expected_version":%d,"priority":5}}}`+"\n", task.ID, task.Version)
	if _, err := io.WriteString(client, req); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("mutation did not enter dispatcher")
	}
	if _, err := io.WriteString(client, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mutation was blocked")
	}
	if !strings.Contains(output.String(), `"id":1`) || !strings.Contains(output.String(), `\"priority\":5`) || strings.Contains(output.String(), `"error"`) {
		t.Fatalf("mutation did not answer normally: %s", output.String())
	}
	result, err := db.StatusForProject(task.ID, "lab")
	if err != nil || result["version"] != task.Version+1 {
		t.Fatalf("mutation was not recorded exactly once: %+v %v", result, err)
	}
}

func TestMCPObservationCancellationExactTypedID(t *testing.T) {
	const briefing = `{"jsonrpc":"2.0","id":9007199254740993,"method":"tools/call","params":{"name":"coordinator_project_briefing","arguments":{}}}`
	const wrong = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"9007199254740993"}}`
	const adjacent = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740992}}`
	const malformed = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740993,"unexpected":true}}`
	const right = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740993}}`
	in, client := io.Pipe()
	defer in.Close()
	defer client.Close()
	r := newRPCReader(in, true)
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(client, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	send(briefing)
	frame := <-r.frames
	send(wrong)
	send(adjacent)
	send(malformed)
	send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":9007199254740992,"requestId":9007199254740993}}`)
	// Reading a subsequent frame proves preceding notifications were processed.
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	<-r.frames
	if frame.ctx.Err() != nil {
		t.Fatal("wrong request id or malformed notification cancelled the read")
	}
	send(right)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := <-r.frames; ok {
		t.Fatal("cancellation became a dispatch")
	}
	if err := <-r.err; err != nil {
		t.Fatal(err)
	}
	if frame.ctx.Err() == nil {
		t.Fatal("matching typed id did not cancel")
	}
	r.finish(frame)
	encoded, err := json.Marshal(response{JSONRPC: "2.0", ID: rawID(frame.req.ID), Result: map[string]bool{"ok": true}})
	if err != nil || !bytes.Contains(encoded, []byte(`"id":9007199254740993`)) {
		t.Fatalf("large numeric request id lost: %s %v", encoded, err)
	}
}

func TestMCPObservationQueueOverflowRefusesUnstartedMutations(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	mission, task, err := db.AdmitProjectTask("lab", "Ready task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	before := directorFixtureRows(t, db)
	observing := make(chan struct{})
	s := &Server{Store: db, Project: "lab", Coordinator: &grant, InspectNativeAssignments: func(ctx context.Context) (activation.NativeAssignmentInventory, error) {
		close(observing)
		<-ctx.Done()
		return activation.NativeAssignmentInventory{}, ctx.Err()
	}}
	in, client := io.Pipe()
	defer in.Close()
	defer client.Close()
	var output bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- s.Serve(in, &output) }()
	if _, err := io.WriteString(client, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"coordinator_project_briefing","arguments":{}}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-observing:
	case <-time.After(5 * time.Second):
		t.Fatal("observation did not begin")
	}
	for i := 0; i <= rpcQueueLimit; i++ {
		req := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"coordinator_task_set_priority","arguments":{"task_id":%q,"expected_version":%d,"priority":5}}}`+"\n", i+2, task.ID, task.Version)
		if _, err := io.WriteString(client, req); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-done:
		if !errors.Is(err, errRPCQueueFull) {
			t.Fatalf("queue overload not reported: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("queue overflow did not release observation")
	}
	if output.Len() != 0 || before != directorFixtureRows(t, db) {
		t.Fatalf("overflow dispatched queued mutation: %s", output.String())
	}
}
