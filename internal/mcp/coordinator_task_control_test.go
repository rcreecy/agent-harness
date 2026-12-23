package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestCoordinatorTaskControlsFenceGrantScopeAndTaskVersion(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, task, err := db.AdmitProjectTask("lab", "delegated task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, peer, err := db.AdmitProjectTask("lab", "same project, different mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, foreign, err := db.AdmitProjectTask("other", "different project", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	coordinator := &Server{Store: db, Project: "lab", Coordinator: &grant, RetireCompletedManagedWriter: func(string, bool) (any, error) {
		t.Fatal("context must never invoke writer retirement")
		return nil, nil
	}}
	view, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_context", map[string]any{})
	if err != nil || view["available"] != true || view["managed_writer_retirement_delegated"] != false {
		t.Fatalf("planning grant incorrectly advertised writer retirement: %+v, %v", view, err)
	}
	worker := &Server{Store: db, Project: "lab"}
	coordinatorTools, err := coordinator.dispatch("tools/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	workerTools, err := worker.dispatch("tools/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"coordinator_task_set_priority", "coordinator_task_block", "coordinator_task_unblock"} {
		if !strings.Contains(store.Marshal(coordinatorTools), `"name":"`+name+`"`) || strings.Contains(store.Marshal(workerTools), `"name":"`+name+`"`) {
			t.Fatalf("unexpected capability advertisement for %s", name)
		}
	}
	priority := func(id string, version int) map[string]any {
		return map[string]any{"task_id": id, "expected_version": version, "priority": 5}
	}
	block := func(id string, version int) map[string]any {
		return map[string]any{"task_id": id, "expected_version": version, "cause": "FIXTURE", "detail": "isolated hold", "unblock_condition": "fixture ready"}
	}
	unblock := func(id string, version int) map[string]any {
		return map[string]any{"task_id": id, "expected_version": version, "resolution": "fixture ready"}
	}
	if _, err := callCoordinatorTaskFixture(t, worker, "coordinator_task_set_priority", priority(task.ID, 1)); err == nil {
		t.Fatal("shared worker connection changed coordinator priority")
	}
	for _, target := range []core.Task{peer, foreign} {
		if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_set_priority", priority(target.ID, 1)); err == nil {
			t.Fatal("coordinator changed priority outside the delegated mission")
		}
		if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_block", block(target.ID, 1)); err == nil {
			t.Fatal("coordinator held a task outside the delegated mission")
		}
	}
	if _, err := db.BlockTask("lab", peer.ID, 1, "FIXTURE", "out-of-scope hold", "fixture ready"); err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_unblock", unblock(peer.ID, 2)); err == nil {
		t.Fatal("coordinator released a valid hold outside the delegated mission")
	}
	missingPriority := map[string]any{"task_id": task.ID, "expected_version": 1}
	if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_set_priority", missingPriority); err == nil {
		t.Fatal("omitted priority quietly defaulted to zero")
	}
	adjusted, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_set_priority", priority(task.ID, 1))
	if err != nil || adjusted["priority"] != float64(5) || adjusted["version"] != float64(2) || adjusted["actor"] != "coordinator" {
		t.Fatalf("priority result = %+v, %v", adjusted, err)
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_block", block(task.ID, 1)); err == nil {
		t.Fatal("stale hold version was accepted")
	}
	held, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_block", block(task.ID, 2))
	if err != nil || held["state"] != core.Blocked || held["version"] != float64(3) || held["actor"] != "coordinator" {
		t.Fatalf("hold result = %+v, %v", held, err)
	}
	released, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_unblock", unblock(task.ID, 3))
	if err != nil || released["state"] != core.Ready || released["version"] != float64(4) || released["actor"] != "coordinator" {
		t.Fatalf("resolution result = %+v, %v", released, err)
	}
	if _, err := db.RevokeCoordinatorGrant("lab", grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_block", block(task.ID, 4)); err == nil {
		t.Fatal("revoked grant retained task controls")
	}
	if status, err := db.StatusForProject(task.ID, "lab"); err != nil || status["state"] != core.Ready || status["version"] != 4 || status["priority"] != 5 {
		t.Fatalf("scoped task state = %+v, %v", status, err)
	}
	if status, err := db.StatusForProject(peer.ID, "lab"); err != nil || status["state"] != core.Blocked || status["version"] != 2 {
		t.Fatalf("out-of-scope hold changed: %+v, %v", status, err)
	}
}

func TestCoordinatorTerminalGrantAdvertisesReadbackWithoutMutations(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorInitializationGrant("lab", "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorInitializeMission(grant, "initialize", "verify terminal capability discovery"); err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProjectRole("worker", "lab", core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	task, err := db.CoordinatorAdmitTask(grant, "work", "bounded fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.Claim(task.ID, "worker", task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Checkpoint(a, "fixture"); err != nil {
		t.Fatal(err)
	}
	evidence, err := db.SubmitEvidence(a, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(a, evidence); err != nil {
		t.Fatal(err)
	}
	if transition, err := db.ContinueMission("lab", grant.MissionID, "finish"); err != nil || transition["mission_state"] != core.MissionCompleted {
		t.Fatalf("terminal state = %+v, %v", transition, err)
	}
	if err := db.ValidateCoordinatorGrant(grant); err != nil {
		t.Fatalf("terminal binding could not reopen for discovery: %v", err)
	}
	server := &Server{Store: db, Project: "lab", Coordinator: &grant}
	tools, err := server.dispatch("tools/list", nil)
	items := store.Marshal(tools)
	if err != nil || !strings.Contains(items, `"name":"coordinator_context"`) || !strings.Contains(items, `"name":"project_status"`) {
		t.Fatalf("terminal mission lost discovery: %s, %v", items, err)
	}
	for _, name := range []string{"coordinator_initialize", "coordinator_task_admit", "coordinator_set_concurrency", "coordinator_task_set_priority",
		"coordinator_task_block", "coordinator_task_unblock", "coordinator_reconcile", "coordinator_provision_reviewer"} {
		if strings.Contains(items, `"name":"`+name+`"`) {
			t.Fatalf("terminal mission advertised mutation %s", name)
		}
	}
	context, err := callCoordinatorTaskFixture(t, server, "coordinator_context", map[string]any{})
	if err != nil || context["mission_state"] != core.MissionCompleted || context["available"] != true || context["mutations_available"] != false {
		t.Fatalf("terminal context = %+v, %v", context, err)
	}
	if _, err := callCoordinatorTaskFixture(t, server, "coordinator_set_concurrency", map[string]any{"expected_version": 1, "limit": 1}); err == nil {
		t.Fatal("terminal grant allowed direct mutation despite its capability advertisement")
	}
}

func callCoordinatorTaskFixture(t *testing.T, server *Server, tool string, args map[string]any) (map[string]any, error) {
	t.Helper()
	request := json.RawMessage(store.Marshal(map[string]any{"name": tool, "arguments": args}))
	result, err := server.dispatch("tools/call", request)
	if err != nil {
		return nil, err
	}
	var response struct {
		Content []struct{ Text string }
	}
	if err := json.Unmarshal([]byte(store.Marshal(result)), &response); err != nil || len(response.Content) != 1 {
		t.Fatalf("unexpected coordinator response: %+v, %v", result, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(response.Content[0].Text), &payload); err != nil {
		t.Fatal(err)
	}
	return payload, nil
}
