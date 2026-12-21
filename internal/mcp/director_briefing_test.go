package mcp

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

func TestDirectorBriefingScopedRead(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, task, err := db.AdmitProjectTask("lab", "Guide review", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AdmitProjectTask("lab", "FOREIGN_94", "TEST"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.BlockTask("lab", task.ID, task.Version, "DEPENDENCY", "fixture", "tests pass"); err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Project: "lab", Coordinator: &grant}
	beforeRows := directorFixtureRows(t, db)
	before, err := db.ProjectSnapshot("lab")
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		v, err := callCoordinatorTaskFixture(t, s, "coordinator_director_briefing", map[string]any{})
		if err != nil || strings.Contains(store.Marshal(v), "FOREIGN_94") || v["mission_id"] != grant.MissionID || !strings.Contains(v["brief"].(string), "Guide review waits until tests pass") {
			t.Fatalf("scope: %v %v", v, err)
		}
	}
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_director_briefing", map[string]any{"unexpected": true}); err == nil {
		t.Fatal("unknown arg accepted")
	}
	worker := &Server{Store: db, Project: "lab"}
	for server, want := range map[*Server]bool{s: true, worker: false} {
		catalog, err := server.dispatch("tools/list", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"coordinator_director_briefing", "coordinator_director_plan"} {
			if strings.Contains(store.Marshal(catalog), "\"name\":\""+name+"\"") != want {
				t.Fatal("unexpected advertised operation " + name)
			}
		}
	}
	if v, err := callCoordinatorTaskFixture(t, worker, "coordinator_director_briefing", map[string]any{}); err == nil || v != nil {
		t.Fatal("worker retrieved mission")
	}
	if afterRows := directorFixtureRows(t, db); beforeRows != afterRows {
		t.Fatal("logical SQLite rows changed")
	}
	after, err := db.ProjectSnapshot("lab")
	if err != nil || store.Marshal(before) != store.Marshal(after) {
		t.Fatal("read changed project state")
	}
	if _, err := db.RevokeCoordinatorGrant("lab", grant.Version); err != nil {
		t.Fatal(err)
	}
	if v, err := callCoordinatorTaskFixture(t, s, "coordinator_director_briefing", map[string]any{}); err == nil || v != nil {
		t.Fatal("displaced grant retrieved mission")
	}
}

func TestDirectorBriefingProjection(t *testing.T) {
	var p store.MissionProgress
	if err := json.Unmarshal([]byte(`{"task_states":{"ACCEPTED":3,"SUPERSEDED":2},"accepted_tasks":{"items":[{"task_id":"a","acceptance":{"status":"RECORDED","evidence_id":"e1"}},{"task_id":"b","acceptance":{"status":"RECORDED","evidence_id":"e2"}},{"task_id":"c","acceptance":{"status":"RECORDED","evidence_id":"e3"}}]},"task_blockers":{"items":[{"task_id":"review","cause":"waiting on tests","unblock_condition":"tests pass"}]}}`), &p); err != nil {
		t.Fatal(err)
	}
	var inventory activation.NativeAssignmentInventory
	if err := json.Unmarshal([]byte(`{"assignments":[{"task_id":"writer","reservation_id":"r1","execution":"OBSERVED_ACTIVE"}]}`), &inventory); err != nil {
		t.Fatal(err)
	}
	g := store.CoordinatorGrant{ProjectID: "p", MissionID: "m", Version: 4}
	m := store.CoordinatorMissionAvailability{State: "ACTIVE", Objective: "Parser upgrade"}
	v := projectDirector(g, m, &p, &inventory, nil, nil, time.Unix(1, 0))
	if v.Accepted == nil || *v.Accepted != 3 || v.Active == nil || *v.Active != 1 || v.TaskStates["SUPERSEDED"] != 2 || !strings.Contains(v.Brief, "tests pass") || !strings.Contains(v.Brief, "unconfirmed") {
		t.Fatalf("%+v", v)
	}
	t.Log(v.Brief)
	t.Log(store.Marshal(v))
	p.AcceptedTasks.Items[0], p.AcceptedTasks.Items[2] = p.AcceptedTasks.Items[2], p.AcceptedTasks.Items[0]
	shuffled := projectDirector(g, m, &p, &inventory, nil, nil, time.Unix(1, 0))
	if store.Marshal(shuffled) != store.Marshal(v) {
		t.Fatal("shuffled evidence changed the view")
	}
	inventory.Assignments = nil
	inventory.Truncated = true
	m.Objective = strings.Repeat("界", 1000)
	v = projectDirector(g, m, &p, &inventory, nil, nil, time.Time{})
	if v.Active != nil || !v.ActivityPartial || v.ObservedAt != "" || utf8.RuneCountInString(v.Brief) > 640 || strings.Count(v.Brief, "\n") > 7 {
		t.Fatalf("%+v", v)
	}
	m.Objective = "\x1b[31m[click](javascript:example) SECRET_72"
	v = projectDirector(g, m, nil, nil, nil, nil, time.Time{})
	if strings.Contains(store.Marshal(v), "SECRET_72") || strings.Contains(store.Marshal(v), "javascript") {
		t.Fatal("unsafe record text")
	}
	m.InitializationPending = true
	m.State = "PENDING_INITIALIZATION"
	v = projectDirector(g, m, nil, nil, nil, nil, time.Time{})
	if !strings.Contains(v.Brief, "Provide an objective") {
		t.Fatal(v.Brief)
	}
}

func TestDirectorDecisionsAndRecovery(t *testing.T) {
	var inventory activation.NativeAssignmentInventory
	if err := json.Unmarshal([]byte(`{"assignments":[
	{"task_id":"review","reservation_id":"r7","assignment_id":"a7","generation":2,"started_turn_id":"original-turn","execution":"WAITING_ON_APPROVAL","native_interaction":"NATIVE_CLIENT_REQUIRED","turn_status":"inProgress","turn_id":"original-turn","native_session_id":"native-review","execution_slot":"HELD"},
	{"task_id":"docs","reservation_id":"docs","execution":"OBSERVED_ACTIVE"},
	{"task_id":"expired","reservation_id":"old","execution":"WAITING_ON_APPROVAL","turn_status":"completed"},
	{"task_id":"repair","reservation_id":"pending","start_receipt_unconfirmed":true,"delivery_state":"UNKNOWN","execution":"RUNTIME_UNCONFIRMED"}]}`), &inventory); err != nil {
		t.Fatal(err)
	}
	g := store.CoordinatorGrant{ProjectID: "p", MissionID: "m", Version: 4}
	v := projectDirector(g, store.CoordinatorMissionAvailability{State: "ACTIVE", Objective: "Parser"}, nil, &inventory, nil, nil, time.Unix(1, 0))
	reviews := []store.PendingNativeReview{{TaskID: "q1", Version: 3, EvidenceID: "e3", Outcome: "PASS"}, {TaskID: "q1", Version: 3, EvidenceID: "e3", Outcome: "PASS"}}
	addDirectorDecisions(&v, &inventory, reviews, true)
	addDirectorRecovery(&v, &inventory, []store.NativeWorkerRequest{{NativeWorkerReservation: store.NativeWorkerReservation{ID: "pending", ProjectID: "p", MissionID: "m", RequestID: "r7", State: "UNKNOWN"}}}, true)
	v.finish()
	if len(v.Decisions) != 2 || v.Decisions[0].Owner != "NATIVE_OPERATOR" || v.Decisions[1].Owner != "DIRECTOR" || v.Active == nil || *v.Active != 1 {
		t.Fatalf("%+v", v)
	}
	for _, r := range v.Recovery {
		if r.Reservation == "r7" && (r.Receipt != "RECORDED" || r.Handoff != "UNCONFIRMED" || r.OriginalTurn != "original-turn") {
			t.Fatalf("%+v", r)
		}
		if r.Reservation == "pending" && (r.Receipt != "UNCONFIRMED" || r.Delivery != "UNKNOWN" || r.Request != "r7") {
			t.Fatalf("%+v", r)
		}
	}
	if v.Lead == nil || v.Lead.Kind != "UNCERTAIN_DELIVERY" {
		t.Fatal(v.Brief)
	}
	// A conflicting version suppresses the choice until a refreshed read.
	v.Decisions = nil
	addDirectorDecisions(&v, nil, append(reviews, store.PendingNativeReview{TaskID: "q1", Version: 2, EvidenceID: "e2"}), true)
	if len(v.Decisions) != 0 || v.DecisionCoverage != "PARTIAL" {
		t.Fatal(v.Decisions)
	}
}

func TestDirectorBriefingRevocationDuringObservation(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, _, err := db.AdmitProjectTask("lab", "FOREIGN_94", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := &Server{Project: "lab", Store: db, Coordinator: &grant, InspectNativeAssignments: func(context.Context) (activation.NativeAssignmentInventory, error) {
		calls++
		if _, err := db.RevokeCoordinatorGrant("lab", grant.Version); err != nil {
			t.Fatal(err)
		}
		return activation.NativeAssignmentInventory{}, nil
	}}
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_director_briefing", map[string]any{})
	if err == nil || v != nil || calls != 1 || strings.Contains(err.Error(), "FOREIGN_94") {
		t.Fatalf("%+v %v calls=%d", v, err, calls)
	}
}

func TestDirectorSkillPackage(t *testing.T) {
	skill, err := os.ReadFile("../../docs/skills/harness/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	refs, err := os.ReadFile("../../docs/skills/harness/references/inspection.md")
	if err != nil {
		t.Fatal(err)
	}
	body := string(skill)
	if !strings.HasPrefix(body, "---\nname: harness\n") && !strings.HasPrefix(body, "---\r\nname: harness\r\n") {
		t.Fatal("front matter")
	}
	for _, required := range []string{"project_status", "coordinator_context", "read-only", "no mutation", "unrelated coding", "grant version", "references/inspection.md"} {
		if !strings.Contains(body, required) {
			t.Fatalf("missing %q", required)
		}
	}
	allowed := map[string]bool{"coordinator_context": true, "coordinator_director_briefing": true, "coordinator_native_assignments": true, "coordinator_approval_inbox": true, "coordinator_task_neighborhood": true, "coordinator_integration_candidates": true, "coordinator_director_plan": true, "coordinator_teams": true, "coordinator_team_definition": true, "coordinator_agent_definitions": true, "coordinator_agent_definition": true, "coordinator_capacity_plan": true}
	for _, name := range regexp.MustCompile("coordinator_[a-z_]+").FindAllString(body+string(refs), -1) {
		if !allowed[name] {
			t.Fatalf("non-read operation %q", name)
		}
	}
	for _, scenario := range []string{"Fresh ordinary chat", "Pending initialization", "Status", "Recovery", "Planning", "Approval", "Unrelated coding"} {
		if !strings.Contains(string(refs), scenario) {
			t.Fatal("missing static walkthrough " + scenario)
		}
	}
}

func TestDirectorPlanDraft(t *testing.T) {
	input := directorPlanInput{Outcome: "Tested calculator", Exclusions: "No remote publication", Deliverables: "Implementation, tests and guide", SuccessCriteria: "Independent exact revision checks"}
	grant := store.CoordinatorGrant{ProjectID: "p", MissionID: "m", Version: 4, MaxConcurrency: 3}
	team := store.TeamDefinition{Name: "engineering", Version: 2, Stages: []store.TeamStage{
		{ID: "implement", Role: "implementation", Gate: "COMMITTED_ARTIFACT", AgentDefinition: &store.AgentDefinitionRef{Name: "dev", Version: 3}},
		{ID: "review", Role: "reviewer", Gate: "INDEPENDENT_REVIEW", AgentDefinition: &store.AgentDefinitionRef{Name: "review", Version: 2}, Prerequisites: []string{"implement"}}}}
	capacity := store.CapacityPlan{Demand: store.CapacityDemand{OrdinaryWorkspaces: 1, CaptureSnapshots: 1, ExecutionSlots: 2, Provisions: 3}, ExecutionSlots: store.NativeWorkerProvisionBudget{Remaining: 2}, Provisions: store.NativeWorkerProvisionBudget{Remaining: 4}, Ordinary: store.WorkspaceReservationCapacity{Remaining: 2}, CaptureSnapshots: store.NativeWorkerProvisionBudget{Remaining: 1}}
	v := projectDirectorPlan(grant, store.CoordinatorMissionAvailability{}, input, &team, capacity)
	if v.Fit != "FITS_STATED_COUNTS" || v.Team.Version != 2 || v.Stages[1].Profile.Version != 2 || v.Stages[1].Prerequisites[0] != "implement" {
		t.Fatalf("%+v", v)
	}
	t.Log(v.Summary)
	repairAllowance := 1
	input.RepairAllowance = &repairAllowance
	capacity.Demand = store.CapacityDemand{OrdinaryWorkspaces: 3, RepairWorkspaces: 1, ExecutionSlots: 3, Provisions: 7}
	capacity.ExecutionSlots.Remaining = 3
	capacity.Provisions.Remaining = 6
	capacity.Shortfalls = []string{"PROVISIONS"}
	v = projectDirectorPlan(grant, store.CoordinatorMissionAvailability{}, input, nil, capacity)
	if v.Fit != "CONSTRAINED" || v.RepairAllowance != 1 || !strings.Contains(v.Summary, "shortfall: 1") || !strings.Contains(v.Summary, "Staggering") {
		t.Fatalf("%+v", v)
	}
	t.Log(v.Summary)
	capacity.Demand.ExecutionSlots = 4
	v = projectDirectorPlan(grant, store.CoordinatorMissionAvailability{}, input, nil, capacity)
	if v.RequestedIncrease != 1 || !strings.Contains(v.Summary, "protected authority") {
		t.Fatalf("%+v", v)
	}
}

func TestDirectorPlanScopedRead(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, _, err := db.AdmitProjectTask("lab", "plan", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := db.CoordinatorPublishAgentDefinition(g, "dev", 0, store.AgentDefinitionInput{Role: "implementation", Description: "fixture writer", Instructions: "Implement fixture"})
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := db.CoordinatorPublishAgentDefinition(g, "review", 0, store.AgentDefinitionInput{Role: "reviewer", Description: "fixture reviewer", Instructions: "Verify fixture"})
	if err != nil {
		t.Fatal(err)
	}
	team, err := db.CoordinatorPublishTeamDefinition(g, "engineering", 0, []store.TeamStage{{ID: "review", Objective: "Independent check", Role: "reviewer", Gate: "INDEPENDENT_REVIEW", Prerequisites: []string{"implement"}, AgentDefinition: &reviewer.AgentDefinitionRef}, {ID: "implement", Objective: "Write fixture", Role: "implementation", Gate: "TEST", AgentDefinition: &writer.AgentDefinitionRef}})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Project: "lab", Coordinator: &g}
	beforeRows := directorFixtureRows(t, db)
	before, err := db.ProjectSnapshot("lab")
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"outcome": "feature", "exclusions": "production", "deliverables": "tested code", "success_criteria": "independent review", "ordinary_workspaces": 1, "repair_workspaces": 0, "repair_allowance": 0, "capture_snapshots": 1, "execution_slots": 1, "provisions": 3}
	args["team_name"] = team.Name
	args["team_version"] = team.Version
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_director_plan", args)
	if err != nil || v["fit"] != "FITS_STATED_COUNTS" || store.Marshal(v["dependency_order"]) != "[\"implement\",\"review\"]" || !strings.Contains(store.Marshal(v), "\"profile\":{\"name\":\"dev\",\"version\":1}") {
		t.Fatalf("%+v %v", v, err)
	}
	args["execution_slots"] = 3
	wave, err := callCoordinatorTaskFixture(t, s, "coordinator_director_plan", args)
	if err != nil || wave["fit"] != "CONSTRAINED" || !strings.Contains(store.Marshal(wave["alternative"]), "\"conditional_waves\":2") || !strings.Contains(wave["summary"].(string), "3 total provisions unchanged") {
		t.Fatalf("%+v %v", wave, err)
	}
	args["repair_allowance"] = 2
	wave, err = callCoordinatorTaskFixture(t, s, "coordinator_director_plan", args)
	if err != nil || wave["fit"] != "CONSTRAINED" || !strings.Contains(store.Marshal(wave["alternative"]), "\"status\":\"CONSTRAINED\"") {
		t.Fatalf("inconsistent contingency wave %+v %v", wave, err)
	}
	args["repair_allowance"] = 0
	args["execution_slots"] = 1
	args["provisions"] = nil
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_director_plan", args); err == nil {
		t.Fatal("null estimate accepted")
	}
	args["provisions"] = 3
	args["mission_id"] = "FOREIGN_94"
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_director_plan", args); err == nil {
		t.Fatal("foreign scope accepted")
	}
	if afterRows := directorFixtureRows(t, db); beforeRows != afterRows {
		t.Fatal("logical SQLite rows changed")
	}
	after, err := db.ProjectSnapshot("lab")
	if err != nil || store.Marshal(before) != store.Marshal(after) {
		t.Fatal("planning mutated state")
	}
}

func TestDirectorHealthAndReport(t *testing.T) {
	var p store.MissionProgress
	if err := json.Unmarshal([]byte(`{"task_states":{"VERIFYING":1},"completion_state":"BLOCKED","completion_blockers":{"unverified_integrated_checks":1}}`), &p); err != nil {
		t.Fatal(err)
	}
	g := store.CoordinatorGrant{ProjectID: "p", MissionID: "m", Version: 4}
	m := store.CoordinatorMissionAvailability{State: "ACTIVE", Objective: "SECRET_72 C:\\private\\key"}
	v := projectDirector(g, m, &p, nil, nil, nil, time.Unix(1, 0))
	v.Health.HookCoverage = "observed_metadata_only"
	v.Health.HookEvent = "Stop"
	v.Health.Scheduler.Registration = "WAKE_RECORDED"
	v.finish()
	report := v.Report
	v.finish()
	if v.Report != report || strings.Contains(report, "SECRET_72") || strings.Contains(report, "private") || !strings.Contains(report, "unverified_integrated_checks") || !strings.Contains(report, "Stop") || !strings.Contains(report, "UNKNOWN") || v.TaskStates["VERIFYING"] != 1 || v.Accepted == nil || *v.Accepted != 0 {
		t.Fatalf("%+v\n%s", v, report)
	}
	t.Log(report)
}

// Compare all logical rows in disposable snapshots, including authority,
// budgets, evidence and scheduler state that the project summary omits.
func directorFixtureRows(t *testing.T, s *store.Store) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if err := s.Backup(path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	names, err := db.Query("SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for names.Next() {
		var n string
		if err := names.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	if err := names.Err(); err != nil {
		t.Fatal(err)
	}
	names.Close()
	var all []string
	for _, table := range tables {
		rows, err := db.Query("SELECT * FROM \"" + strings.ReplaceAll(table, "\"", "\"\"") + "\"")
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		var records []string
		for rows.Next() {
			values := make([]any, len(columns))
			ptrs := make([]any, len(columns))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			records = append(records, store.Marshal(values))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		sort.Strings(records)
		all = append(all, table+":"+store.Marshal(records))
	}
	return strings.Join(all, "\n")
}

func TestDirectorBriefingFencedAndCancelledRead(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	mission, _, err := db.AdmitProjectTask("lab", "fixture", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorGrant("lab", mission.MissionID, "coordinator", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := &Server{Store: db, Project: "lab", Coordinator: &g, InspectNativeAssignments: func(context.Context) (activation.NativeAssignmentInventory, error) {
		calls++
		return activation.NativeAssignmentInventory{}, context.Canceled
	}}
	before := directorFixtureRows(t, db)
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_director_briefing", map[string]any{})
	if err != nil || v["observed_active"] != nil || v["activity_partial"] != true || calls != 1 || before != directorFixtureRows(t, db) {
		t.Fatalf("canceled read %+v %v", v, err)
	}
	// An external test-only change after observation invalidates its data.
	s.InspectNativeAssignments = func(context.Context) (activation.NativeAssignmentInventory, error) {
		calls++
		if err := db.SetDispatchModeWithManifest("PAUSED", nil); err != nil {
			t.Fatal(err)
		}
		return activation.NativeAssignmentInventory{Assignments: []activation.NativeAssignmentStatus{{Execution: "OBSERVED_ACTIVE"}}}, nil
	}
	v, err = callCoordinatorTaskFixture(t, s, "coordinator_director_briefing", map[string]any{})
	if err != nil || calls != 2 || v["observed_active"] != nil || v["activity_partial"] != true {
		t.Fatalf("epoch drift %+v %v calls %d", v, err, calls)
	}
}
