package mcp

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestCoordinatorGraphRetrievalEvaluation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evaluation.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mission, _, err := db.AdmitProjectTask("evaluation", "Matched retrieval scenario", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	const firstSession, replacement, worker = "coordinator-first", "coordinator-replacement", "fixture-worker"
	for _, session := range []string{firstSession, replacement} {
		if err := db.EnrollSessionForProject(session, mission.ProjectID); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.EnrollSessionForProjectRole(worker, mission.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant(mission.ProjectID, mission.MissionID, firstSession, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	addWorkstream := func(name string) store.Workstream {
		t.Helper()
		item, err := db.CoordinatorCreateWorkstream(grant, name, name, name+" objective")
		if err != nil {
			t.Fatal(err)
		}
		return item
	}
	engineering, writing := addWorkstream("engineering"), addWorkstream("writing")
	admit := func(name, stream string, prerequisites ...string) core.Task {
		t.Helper()
		task, err := db.CoordinatorAdmitTaskInWorkstream(grant, name, name, "TEST", core.RoleImplementation, prerequisites, stream)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	shared := admit("interface", engineering.ID)
	assignment, err := db.Claim(shared.ID, worker, shared.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Checkpoint(assignment, "Shared input"); err != nil {
		t.Fatal(err)
	}
	evidence, err := db.SubmitEvidence(assignment, "TEST", "OBSERVED", "sha256:fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Accept(assignment, evidence); err != nil {
		t.Fatal(err)
	}
	implementation := admit("implementation-repair", engineering.ID, shared.ID)
	documentation := admit("docs", writing.ID, shared.ID)
	finish := admit("integration", engineering.ID, implementation.ID, documentation.ID)

	// Seed superseded assignment and failed claim as durable fixture records.
	// The graph is expected to retain the former attempt and omit its claim.
	sqlDB, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	tx, err := sqlDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	stamp := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec("UPDATE tasks SET generation=2 WHERE id=?", implementation.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at)
		VALUES('failed-generation',?,?,1,'QUARANTINED',?)`, implementation.ID, worker, stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at,source)
		VALUES('fixture-failed-review',?,'failed-generation',1,'TEST','CLAIM','FAIL','sha256:fixture-old',?,'WORKER')`, implementation.ID, stamp); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	type relation struct {
		From string `json:"from"`
		Kind string `json:"rel"`
		To   string `json:"to"`
	}
	dependencies := []relation{
		{"task:" + finish.ID, "DEPENDS_ON", "task:" + implementation.ID},
		{"task:" + finish.ID, "DEPENDS_ON", "task:" + documentation.ID},
		{"task:" + implementation.ID, "DEPENDS_ON", "task:" + shared.ID},
		{"task:" + documentation.ID, "DEPENDS_ON", "task:" + shared.ID},
	}
	query := map[string]any{"task_id": finish.ID, "direction": "inputs", "depth": 2}
	read := func(server *Server, operation string, args map[string]any) map[string]any {
		t.Helper()
		payload, err := callCoordinatorTaskFixture(t, server, operation, args)
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	measure := func(server *Server) (string, string) {
		t.Helper()
		var baseline, graph string
		var baselineTimes, graphTimes []time.Duration
		for range 7 {
			start := time.Now()
			b := store.Marshal([]any{read(server, "coordinator_context", map[string]any{}),
				read(server, "project_status", map[string]any{})})
			baselineTimes = append(baselineTimes, time.Since(start))
			start = time.Now()
			g := store.Marshal(read(server, "coordinator_task_neighborhood", query))
			graphTimes = append(graphTimes, time.Since(start))
			if (baseline != "" && b != baseline) || (graph != "" && g != graph) {
				t.Fatal("unchanged committed state produced inconsistent retrieval")
			}
			baseline, graph = b, g
		}
		slices.Sort(baselineTimes)
		slices.Sort(graphTimes)
		t.Logf("baseline %d JSON bytes median %s; graph adds %d JSON bytes median %s; shared task identifiers baseline=%d added=%d",
			len(baseline), baselineTimes[3], len(graph), graphTimes[3], strings.Count(baseline, shared.ID), strings.Count(graph, shared.ID))
		return baseline, graph
	}
	original := &Server{Store: db, Project: mission.ProjectID, Coordinator: &grant}
	baseline, graph := measure(original)
	missing := func(payload string) int {
		// Compare exact dependency tuples, never bare task-ID co-occurrence.
		var doc any
		if err := json.Unmarshal([]byte(payload), &doc); err != nil {
			t.Fatal(err)
		}
		found := make(map[relation]bool)
		var visit func(any)
		visit = func(value any) {
			switch node := value.(type) {
			case []any:
				for _, member := range node {
					visit(member)
				}
			case map[string]any:
				if node["rel"] == "DEPENDS_ON" {
					from, _ := node["from"].(string)
					to, _ := node["to"].(string)
					found[relation{from, "DEPENDS_ON", to}] = true
				}
				for _, member := range node {
					visit(member)
				}
			}
		}
		visit(doc)
		missing := len(dependencies)
		for _, want := range dependencies {
			if found[want] {
				missing--
			}
		}
		return missing
	}
	var projected struct {
		Edges []relation
		Nodes []struct {
			ID              string
			State           string
			PriorGeneration bool `json:"prior_generation"`
		}
	}
	if err := json.Unmarshal([]byte(graph), &projected); err != nil {
		t.Fatal(err)
	}
	acceptance := relation{"task:" + shared.ID, "ACCEPTED_WITH", "evidence:" + evidence}
	var sharedNodes int
	var priorAttempt bool
	for _, node := range projected.Nodes {
		if node.ID == "task:"+shared.ID {
			sharedNodes++
		}
		if node.ID == "assignment:failed-generation" {
			priorAttempt = node.PriorGeneration && node.State == "QUARANTINED"
		}
	}
	if missing(graph) != 0 || !slices.Contains(projected.Edges, acceptance) || !priorAttempt ||
		strings.Contains(graph, "fixture-failed-review") || sharedNodes != 1 {
		t.Fatalf("incomplete or misleading graph projection: %s", graph)
	}
	next, err := db.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, replacement, grant.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, original, "coordinator_task_neighborhood", query); err == nil {
		t.Fatal("displaced coordinator retrieved the graph")
	}
	_, after := measure(&Server{Store: db, Project: mission.ProjectID, Coordinator: &next})
	if graph != after {
		t.Fatal("replacing the coordinator changed the committed graph")
	}
	t.Logf("dependency tuples missing baseline=%d graph-assisted=%d; exact retained evidence and superseded assignment recovered; historical failed claim omitted",
		missing(baseline), missing(graph))
}
