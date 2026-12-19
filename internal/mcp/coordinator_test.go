package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestCoordinatorWorkstreamToolsRecoverPersistedMembership(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorInitializationGrant("lab", "coordinator", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	coordinator := &Server{Store: db, Project: "lab", Coordinator: &grant}
	worker := &Server{Store: db, Project: "lab"}
	const setHold = "coordinator_workstream_set_hold"
	preinit, err := coordinator.dispatch("tools/list", nil)
	if err != nil || !strings.Contains(store.Marshal(preinit), setHold) {
		t.Fatalf("startup catalog omitted %s: %v", setHold, err)
	}
	create := map[string]any{"request_id": "lane", "name": "Recovery", "objective": "Verify restore readback"}
	if _, err := callCoordinatorTaskFixture(t, worker, "coordinator_workstream_create", create); err == nil {
		t.Fatal("worker created a workstream")
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_workstream_create", create); err == nil {
		t.Fatal("pending mission created a workstream")
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_initialize", map[string]any{
		"request_id": "init", "objective": "Verify the isolated workspace",
	}); err != nil {
		t.Fatal(err)
	}
	context, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_context", map[string]any{})
	if err != nil || context["mission_objective"] != "Verify the isolated workspace" || context["mission_version"] != float64(2) {
		t.Fatalf("coordinator cannot reconstruct the authoritative objective: %#v, %v", context, err)
	}
	lane, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_workstream_create", create)
	if err != nil || lane["workstream_id"] == "" {
		t.Fatalf("workstream creation failed: %v, %v", lane, err)
	}
	laneID, ok := lane["workstream_id"].(string)
	if !ok {
		t.Fatalf("workstream ID was not usable: %#v", lane)
	}
	admission := map[string]any{"request_id": "admit", "objective": "Check the backup", "required_gate": "TEST", "role": "implementation", "workstream_id": laneID}
	task, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_task_admit", admission)
	if err != nil || task["workstream_id"] != laneID {
		t.Fatalf("task membership was unconfirmed: %v, %v", task, err)
	}
	listing, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_workstreams", map[string]any{})
	if err != nil || !strings.Contains(store.Marshal(listing), `"task_counts":{"READY":1}`) {
		t.Fatalf("persisted workstream counts missing: %v, %v", listing, err)
	}
	update := map[string]any{"workstream_id": laneID, "expected_version": 0, "held": true}
	if _, err := callCoordinatorTaskFixture(t, worker, setHold, update); err == nil {
		t.Fatal("worker changed a coordinator workstream hold")
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, setHold, map[string]any{"workstream_id": laneID, "expected_version": 0}); err == nil {
		t.Fatal("missing held value was accepted")
	}
	if hold, err := callCoordinatorTaskFixture(t, coordinator, setHold, update); err != nil || hold["held"] != true || hold["hold_version"] != float64(1) {
		t.Fatalf("hold did not round-trip: %v, %v", hold, err)
	}
	if refreshed, err := callCoordinatorTaskFixture(t, coordinator, "coordinator_workstreams", map[string]any{}); err != nil ||
		!strings.Contains(store.Marshal(refreshed), `"held":true,"hold_version":1`) {
		t.Fatalf("workstream inventory omitted hold: %v, %v", refreshed, err)
	}
	snapshot, err := callCoordinatorTaskFixture(t, coordinator, "project_status", map[string]any{})
	if err != nil || !strings.Contains(store.Marshal(snapshot), `"workstream_id":"`+laneID+`"`) {
		t.Fatalf("project snapshot cannot reconstruct task membership: %v, %v", snapshot, err)
	}
	detail, err := callCoordinatorTaskFixture(t, coordinator, "task_get", map[string]any{"project_id": grant.ProjectID, "task_id": task["task_id"]})
	if err != nil || detail["workstream_id"] != laneID {
		t.Fatalf("task detail omitted its persisted workstream: %v, %v", detail, err)
	}
}

func TestCoordinatorToolsRequireLiveGrantOnDedicatedConnection(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	mission, _, err := db.AdmitProjectTask("lab", "initial task", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("coordinator-native-binding", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator-native-binding", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	worker := &Server{Store: db, Project: "lab"}
	coordinator := &Server{Store: db, Project: "lab", Coordinator: &grant}
	admission := json.RawMessage(`{"name":"coordinator_task_admit","arguments":{"request_id":"new-task","objective":"coordinated task","required_gate":"TEST","role":"implementation"}}`)
	workerTools, err := worker.dispatch("tools/list", nil)
	if err != nil || strings.Contains(store.Marshal(workerTools), "coordinator_task_admit") {
		t.Fatal("worker connection exposed privileged tools")
	}
	if _, err := worker.dispatch("tools/call", admission); err == nil {
		t.Fatal("worker connection admitted a privileged task")
	}
	coordinatorTools, err := coordinator.dispatch("tools/list", nil)
	if err != nil || !strings.Contains(store.Marshal(coordinatorTools), "coordinator_task_admit") ||
		strings.Contains(store.Marshal(coordinatorTools), `"name":"mission_continue"`) {
		t.Fatal("authorized connection did not discover delegated tools")
	}
	var referenceSchema string
	for _, tool := range coordinatorTools.(map[string]interface{})["tools"].([]interface{}) {
		if tool.(map[string]interface{})["name"] == "coordinator_team_publish_reference" {
			referenceSchema = store.Marshal(tool)
		}
	}
	if !strings.Contains(referenceSchema, "Software-development v1/v2: implement, validate.") ||
		!strings.Contains(referenceSchema, "Technical-writing v3: draft, edit, revise, validate.") || !strings.Contains(referenceSchema, `"maxProperties":4`) ||
		!strings.Contains(referenceSchema, "profile pins for implement and validate") || !strings.Contains(referenceSchema, "profile pins for draft, edit, revise and validate") {
		t.Fatal("reference workflow catalog did not describe its exact stage mappings")
	}
	legacy := json.RawMessage(`{"name":"mission_continue","arguments":{"project_id":"lab","mission_id":"` + mission.MissionID + `","session_id":"coordinator-native-binding","request_id":"outside-grant"}}`)
	if _, err := coordinator.dispatch("tools/call", legacy); err == nil {
		t.Fatal("delegated connection fell through to a cooperative mutation")
	}
	context, err := coordinator.dispatch("tools/call", json.RawMessage(`{"name":"coordinator_context","arguments":{}}`))
	if err != nil || strings.Contains(store.Marshal(context), "coordinator-native-binding") {
		t.Fatalf("unexpected coordinator context: %v, %v", context, err)
	}
	for _, limit := range []string{"4", "3"} {
		req := json.RawMessage(`{"name":"coordinator_set_concurrency","arguments":{"expected_version":1,"limit":` + limit + `}}`)
		_, err := coordinator.dispatch("tools/call", req)
		if (limit == "4") != (err != nil) {
			t.Fatalf("unexpected policy outcome for limit %s: %v", limit, err)
		}
	}
	first, err := coordinator.dispatch("tools/call", admission)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := coordinator.dispatch("tools/call", admission)
	if err != nil || store.Marshal(first) != store.Marshal(replay) {
		t.Fatalf("admission replay changed result: %v", err)
	}
	if _, err := db.RevokeCoordinatorGrant("lab", grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := coordinator.dispatch("tools/call", admission); err == nil {
		t.Fatal("running MCP process accepted a revoked grant")
	}
	policy, err := db.ProjectConcurrency("lab")
	if err != nil || policy["limit"] != 3 || policy["version"] != 2 {
		t.Fatalf("unexpected persisted policy: %v, %v", policy, err)
	}
}

func TestCoordinatorInitializesObjectiveBeforeAdmittingWork(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorInitializationGrant("lab", "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{Store: db, Project: "lab", Coordinator: &grant}
	tools, err := server.dispatch("tools/list", nil)
	if err != nil || !strings.Contains(store.Marshal(tools), "coordinator_initialize") ||
		!strings.Contains(store.Marshal(tools), "coordinator_task_admit") ||
		!strings.Contains(store.Marshal(tools), "coordinator_task_set_priority") ||
		!strings.Contains(store.Marshal(tools), "coordinator_set_concurrency") {
		t.Fatalf("unexpected pending tools: %v, %v", tools, err)
	}
	admit := json.RawMessage(`{"name":"coordinator_task_admit","arguments":{"request_id":"task","objective":"test plan","required_gate":"TEST","role":"implementation"}}`)
	if _, err := server.dispatch("tools/call", admit); err == nil {
		t.Fatal("uninitialized slot admitted work")
	}
	concurrency := json.RawMessage(`{"name":"coordinator_set_concurrency","arguments":{"expected_version":1,"limit":1}}`)
	if _, err := server.dispatch("tools/call", concurrency); err == nil {
		t.Fatal("uninitialized slot changed its project concurrency")
	}
	init := json.RawMessage(`{"name":"coordinator_initialize","arguments":{"request_id":"init","objective":"verify the isolated build"}}`)
	first, err := server.dispatch("tools/call", init)
	if err != nil {
		t.Fatal(err)
	}
	activeTools, err := server.dispatch("tools/list", nil)
	if err != nil || store.Marshal(tools) != store.Marshal(activeTools) {
		t.Fatalf("initialization changed the startup tool catalog: %v, %v", activeTools, err)
	}
	second, err := server.dispatch("tools/call", init)
	if err != nil || store.Marshal(first) != store.Marshal(second) {
		t.Fatalf("initialization replay changed the outcome: %v", err)
	}
	if _, err := server.dispatch("tools/call", admit); err != nil {
		t.Fatalf("initialized mission did not permit authorized planning: %v", err)
	}
	if _, err := server.dispatch("tools/call", concurrency); err != nil {
		t.Fatalf("startup catalog's concurrency tool remained unavailable: %v", err)
	}
}
func TestCoordinatorTaskNeighborhoodIsReadOnlyAndScoped(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	mission, task, err := db.AdmitProjectTask("lab", "graph anchor", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("graph-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "graph-coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	const name = "coordinator_task_neighborhood"
	args := map[string]any{"task_id": task.ID, "direction": "both", "relations": []string{"DEPENDS_ON", "PINS"}}
	coordinator := &Server{Store: db, Project: "lab", Coordinator: &grant}
	worker := &Server{Store: db, Project: "lab"}
	for server, want := range map[*Server]bool{coordinator: true, worker: false} {
		catalog, err := server.dispatch("tools/list", nil)
		if err != nil || strings.Contains(store.Marshal(catalog), name) != want {
			t.Fatalf("graph catalog registration: %v", err)
		}
	}
	if _, err := callCoordinatorTaskFixture(t, worker, name, args); err == nil {
		t.Fatal("worker used coordinator graph")
	}
	body, err := callCoordinatorTaskFixture(t, coordinator, name, args)
	if err != nil || body["anchor"] != "task:"+task.ID || body["enrichment"] != "disabled" {
		t.Fatalf("graph MCP envelope: %+v, %v", body, err)
	}
	args["mission_id"] = "foreign"
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
		t.Fatal("graph accepted client scope")
	}
	delete(args, "mission_id")
	if _, err := db.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
		t.Fatal("revoked coordinator read graph")
	}
}

func TestCoordinatorCapacityPlanIsReadOnlyAndScoped(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	mission, _, err := db.AdmitProjectTask("lab", "plan delivery", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("capacity-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "capacity-coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	const name = "coordinator_capacity_plan"
	args := map[string]any{"ordinary_workspaces": 3, "repair_workspaces": 2, "capture_snapshots": 3, "execution_slots": 3, "provisions": 11}
	coordinator := &Server{Store: db, Project: "lab", Coordinator: &grant}
	worker := &Server{Store: db, Project: "lab"}
	for server, want := range map[*Server]bool{coordinator: true, worker: false} {
		catalog, err := server.dispatch("tools/list", nil)
		if err != nil || strings.Contains(store.Marshal(catalog), name) != want {
			t.Fatalf("capacity plan catalog registration: %v", err)
		}
	}
	if _, err := callCoordinatorTaskFixture(t, worker, name, args); err == nil {
		t.Fatal("worker used coordinator planning")
	}
	body, err := callCoordinatorTaskFixture(t, coordinator, name, args)
	if err != nil || !strings.Contains(store.Marshal(body), "ORDINARY_WORKSPACES") || !strings.Contains(store.Marshal(body), "EXECUTION_SLOTS") {
		t.Fatalf("capacity MCP envelope: %+v, %v", body, err)
	}
	delete(args, "repair_workspaces")
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
		t.Fatal("capacity plan accepted missing demand")
	}
	args["repair_workspaces"] = nil
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
		t.Fatal("capacity plan accepted null demand")
	}
	args["repair_workspaces"] = 2
	args["mission_id"] = "foreign"
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
		t.Fatal("capacity plan accepted client scope")
	}
	delete(args, "mission_id")
	if _, err := db.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
		t.Fatal("revoked coordinator read planning")
	}
}

func TestCoordinatorGovernanceIsReadOnlyAndScoped(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	mission, _, err := db.AdmitProjectTask("lab", "inert governance readback", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.EnrollSessionForProject("lab-coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "lab-coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	const name = "coordinator_governance"
	const mutation = "coordinator_governance_decide"
	coordinator := &Server{Store: db, Project: "lab", Coordinator: &grant}
	worker := &Server{Store: db, Project: "lab"}
	foreign := &Server{Store: db, Project: "foreign", Coordinator: &grant}
	body, err := callCoordinatorTaskFixture(t, coordinator, name, map[string]any{})
	if err != nil || body["state"] != "UNENROLLED" || body["operational_impact"] != "UNAVAILABLE" || body["mission_id"] != mission.MissionID {
		t.Fatalf("unexpected governance MCP projection %+v %v", body, err)
	}
	catalog, err := coordinator.dispatch("tools/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	var shapes struct {
		Tools []struct {
			Name        string
			Annotations map[string]bool
		}
	}
	if err := json.Unmarshal([]byte(store.Marshal(catalog)), &shapes); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range shapes.Tools {
		if tool.Name == name {
			found = tool.Annotations["readOnlyHint"]
		}
	}
	if !found || strings.Contains(store.Marshal(catalog), mutation) {
		t.Fatal("governance tool is not exclusively read-only")
	}
	for _, server := range []*Server{worker, foreign} {
		if _, err := callCoordinatorTaskFixture(t, server, name, map[string]any{}); err == nil {
			t.Fatal("unscoped connection read governance")
		}
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, mutation, map[string]any{}); err == nil {
		t.Fatal("production governance mutation is callable")
	}
	for _, args := range []map[string]any{{"mission_id": "foreign"}, {"receipt": "forged"}, {"limit": 17}, {"request_id": "absent"}} {
		if _, err := callCoordinatorTaskFixture(t, coordinator, name, args); err == nil {
			t.Fatal("invalid or unavailable governance request accepted", args)
		}
	}
	maintenance := grant
	maintenance.AllowWorkspaceCleanup = true
	server := &Server{Store: db, Project: "lab", Coordinator: &maintenance}
	if _, err := callCoordinatorTaskFixture(t, server, name, map[string]any{}); err == nil {
		t.Fatal("maintenance grant read governance")
	}
	if _, err := db.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, coordinator, name, map[string]any{}); err == nil {
		t.Fatal("displaced grant read governance")
	}
}
