package store

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agent-harness/internal/core"

	"modernc.org/sqlite"
)

func TestTaskNeighborhoodDiamondAndScope(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	admit := func(name string, dependencies ...string) core.Task {
		t.Helper()
		task, err := s.CoordinatorAdmitTask(grant, name, name, "TEST", core.RoleImplementation, dependencies)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	profile, err := s.CoordinatorPublishAgentDefinition(grant, "shared-profile", 0, AgentDefinitionInput{
		Role: core.RoleImplementation, Description: "Shared project definition", Instructions: "Use scoped inputs.",
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CoordinatorAdmitTaskWithProfile(grant, "interface", "interface", "TEST", core.RoleImplementation, nil, "", &profile.AgentDefinitionRef)
	if err != nil {
		t.Fatal(err)
	}
	b := admit("implementation", a.ID)
	c := admit("docs", a.ID)
	d := admit("integration", b.ID, c.ID)
	unrelated := admit("unrelated")
	input := TaskNeighborhoodInput{TaskID: d.ID, Direction: "inputs", Depth: 2, Relations: []string{"DEPENDS_ON"}}
	read := func(g CoordinatorGrant, args TaskNeighborhoodInput) TaskNeighborhood {
		t.Helper()
		view, err := s.CoordinatorTaskNeighborhood(g, args)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	before := read(grant, input)
	if before.Truncated || len(before.Nodes) != 4 || len(before.Edges) != 4 || strings.Contains(Marshal(before), unrelated.ID) {
		t.Fatalf("invalid diamond: %s", Marshal(before))
	}
	reverse := read(grant, TaskNeighborhoodInput{TaskID: a.ID, Direction: "consumers", Relations: input.Relations})
	if len(reverse.Nodes) != 3 || len(reverse.Edges) != 2 || slices.ContainsFunc(reverse.Edges, func(edge neighborhoodEdge) bool { return edge.To != "task:"+a.ID }) {
		t.Fatalf("invalid reverse view: %s", Marshal(reverse))
	}
	var queryID, parent, unused int
	var plan string
	if err := s.db.QueryRow("EXPLAIN QUERY PLAN SELECT task_id FROM task_dependencies WHERE prerequisite_id=? ORDER BY task_id", a.ID).
		Scan(&queryID, &parent, &unused, &plan); err != nil || !strings.Contains(plan, "task_dependencies_prerequisite") {
		t.Fatalf("reverse edge query has no covering index: %s, %v", plan, err)
	}

	writer, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	tx, err := writer.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT INTO task_dependencies VALUES (?,?)", d.ID, unrelated.ID); err != nil {
		t.Fatal(err)
	}
	if during := read(grant, input); Marshal(during) != Marshal(before) {
		t.Fatal("read saw an uncommitted edge")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if after := read(grant, input); Marshal(after) != Marshal(before) {
		t.Fatal("rollback changed the graph")
	}
	if _, err := s.db.Exec("INSERT INTO task_dependencies VALUES (?,?)", d.ID, unrelated.ID); err != nil {
		t.Fatal(err)
	}
	if after := read(grant, input); len(after.Nodes) != 5 {
		t.Fatalf("committed edge missing: %+v", after)
	}

	_, foreign, err := s.AdmitProjectTask(grant.ProjectID, "separate mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	_, otherProject, err := s.AdmitProjectTask("other-project", "foreign project", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	// Use the same project-wide profile in another mission. It must not bridge mission scope.
	if _, err := s.db.Exec("INSERT INTO task_profile_pins(task_id,project_id,name,version) VALUES (?,?,?,?)",
		foreign.ID, grant.ProjectID, profile.Name, profile.Version); err != nil {
		t.Fatal(err)
	}
	// Fault injection checks that a stored out-of-scope edge is never counted.
	if _, err := s.db.Exec("INSERT INTO task_dependencies VALUES (?,?)", d.ID, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if after := read(grant, input); len(after.Nodes) != 5 || strings.Contains(Marshal(after), foreign.ID) {
		t.Fatal("walk crossed the mission boundary")
	}
	withPins := input
	withPins.Relations = []string{"DEPENDS_ON", "PINS"}
	projection := read(grant, withPins)
	if strings.Contains(Marshal(projection), foreign.ID) || !slices.ContainsFunc(projection.Edges, func(e neighborhoodEdge) bool {
		return e.Relation == "PINS" && e.From == "task:"+a.ID && e.To == "profile:shared-profile@1"
	}) {
		t.Fatal("projection lost the scoped pin or crossed through the shared profile")
	}
	for _, id := range []string{foreign.ID, otherProject.ID, "missing-task"} {
		if _, err := s.CoordinatorTaskNeighborhood(grant, TaskNeighborhoodInput{TaskID: id}); err == nil || err.Error() != "task is unavailable in the granted mission" {
			t.Fatalf("foreign anchor revealed scope: %v", err)
		}
	}
	cleanup := grant
	cleanup.CodexExecutable = ""
	cleanup.ArtifactGitExecutable = artifactExecutableFixture(t)
	cleanup.AllowWorkspaceCleanup = true
	if _, err := s.CoordinatorTaskNeighborhood(cleanup, input); err == nil {
		t.Fatal("cleanup mode read graph")
	}
	next, err := s.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CoordinatorTaskNeighborhood(grant, input); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale grant: %v", err)
	}
	if after := read(next, input); len(after.Nodes) != 5 {
		t.Fatal("replacement lost current dependencies")
	}
}

func TestTaskNeighborhoodBoundsAndEvidence(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	a, err := s.CoordinatorAdmitTask(grant, "root", "root", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnrollSessionForProjectRole("graph-writer", grant.ProjectID, core.RoleImplementation); err != nil {
		t.Fatal(err)
	}
	assignment, err := s.Claim(a.ID, "graph-writer", a.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Checkpoint(assignment, "{}"); err != nil {
		t.Fatal(err)
	}
	claim, _, err := s.SubmitWorkerEvidence(grant.ProjectID, assignment, a.RequiredGate, "CLAIM", "PASS", "sha256:fixture-worker")
	if err != nil {
		t.Fatal(err)
	}
	args := TaskNeighborhoodInput{TaskID: a.ID}
	view, err := s.CoordinatorTaskNeighborhood(grant, args)
	if err != nil || !strings.Contains(Marshal(view), claim) || strings.Contains(Marshal(view), "ACCEPTED_WITH") || view.NativeActivity != "not_observed" {
		t.Fatalf("claim was lost or promoted: %s, %v", Marshal(view), err)
	}
	if err := s.Accept(assignment, claim); err == nil {
		t.Fatal("graph read changed acceptance decision")
	}
	accepted, err := s.SubmitEvidence(assignment, a.RequiredGate, "OBSERVED", "sha256:fixture-local")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Accept(assignment, accepted); err != nil {
		t.Fatal(err)
	}
	view, err = s.CoordinatorTaskNeighborhood(grant, args)
	if err != nil || len(view.Nodes) == 0 || view.Nodes[0].AcceptanceStatus != "RECORDED" ||
		!slices.ContainsFunc(view.Edges, func(edge neighborhoodEdge) bool {
			return edge.Relation == "ACCEPTED_WITH" && edge.To == "evidence:"+accepted && edge.SourceID != ""
		}) {
		t.Fatalf("exact acceptance missing: %s, %v", Marshal(view), err)
	}
	for i := 0; i < 72; i++ {
		if _, err := s.CoordinatorAdmitTask(grant, fmt.Sprintf("consumer-%d", i), "consumer", "TEST", core.RoleImplementation, []string{a.ID}); err != nil {
			t.Fatal(err)
		}
	}
	const measureReads = 5
	bound := TaskNeighborhoodInput{TaskID: a.ID, Direction: "consumers", Limit: 64, Relations: []string{"DEPENDS_ON"}}
	prior := ""
	var elapsed []time.Duration
	for range measureReads {
		started := time.Now()
		view, err = s.CoordinatorTaskNeighborhood(grant, bound)
		elapsed = append(elapsed, time.Since(started))
		body := Marshal(view)
		if err != nil || !view.Truncated || len(view.Nodes) > 64 || len(view.Edges) > 128 || len(body) > 16<<10 || (prior != "" && body != prior) {
			t.Fatalf("non-deterministic or unbounded projection: %d/%d/%d, %v", len(view.Nodes), len(view.Edges), len(body), err)
		}
		prior = body
	}
	slices.Sort(elapsed)
	var dependencyRows int
	if err := s.db.QueryRow("SELECT count(*) FROM task_dependencies WHERE prerequisite_id=?", a.ID).Scan(&dependencyRows); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d dependency rows, %d nodes, %d edges, %d JSON bytes, truncated=%t, five reads median=%s range=%s..%s",
		dependencyRows, len(view.Nodes), len(view.Edges), len(prior), view.Truncated, elapsed[len(elapsed)/2], elapsed[0], elapsed[len(elapsed)-1])
	readOnly, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	if actual, err := readOnly.CoordinatorTaskNeighborhood(grant, bound); err != nil || Marshal(actual) != prior {
		t.Fatalf("read-only graph changed: %v", err)
	}
	var provisions, directives int
	if err := s.db.QueryRow("SELECT (SELECT count(*) FROM native_worker_provisions),(SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE')").Scan(&provisions, &directives); err != nil || provisions != 0 || directives != 0 {
		t.Fatalf("graph allocated or dispatched a worker: %d provisions, %d directives, %v", provisions, directives, err)
	}
	if _, err := s.CoordinatorTaskNeighborhood(grant, TaskNeighborhoodInput{TaskID: a.ID, Depth: 3}); err == nil || errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("invalid depth was not rejected: %v", err)
	}
}

func TestTaskNeighborhoodBoundsMalformedAnchor(t *testing.T) {
	s, grant, task := sessionAuthorityFixture(t)
	oversized := strings.Repeat("unrecognized-state", 1400)
	if _, err := s.db.Exec("UPDATE tasks SET state=?,required_gate=? WHERE id=?", oversized, oversized, task.ID); err != nil {
		t.Fatal(err)
	}
	view, err := s.CoordinatorTaskNeighborhood(grant, TaskNeighborhoodInput{TaskID: task.ID})
	if err != nil || len(view.Nodes) != 1 || view.Nodes[0].State != "UNKNOWN" || len(Marshal(view)) > maxNeighborhoodBytes {
		t.Fatalf("invalid stored anchor exceeded scope: nodes=%d, %v", len(view.Nodes), err)
	}
}

// The fixture makes a synchronous change on a second connection as SQLite
// projects a task row. Normal production queries use the real tasks table.
var graphFixtureChange atomic.Pointer[func() error]

func init() {
	sqlite.MustRegisterScalarFunction("test_graph_fixture_change", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if change := graphFixtureChange.Swap(nil); change != nil {
			if err := (*change)(); err != nil {
				return nil, err
			}
		}
		return args[0], nil
	})
}

func TestTaskNeighborhoodConcurrentCommitAndGrantReplacement(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	admit := func(name string, prerequisites ...string) core.Task {
		t.Helper()
		task, err := s.CoordinatorAdmitTask(grant, name, name, "TEST", core.RoleImplementation, prerequisites)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	oldInput := admit("old-input")
	newInput := admit("new-input")
	task := admit("integration", oldInput.ID)

	writer, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := s.db.Exec(`CREATE TEMP VIEW tasks AS SELECT id,mission_id,required_gate,version,generation,
		test_graph_fixture_change(state) AS state FROM main.tasks`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { graphFixtureChange.Store(nil) })
	input := TaskNeighborhoodInput{TaskID: task.ID, Direction: "inputs", Relations: []string{"DEPENDS_ON"}}
	check := func(view TaskNeighborhood, err error, expectedVersion int, parent string) {
		t.Helper()
		if err != nil || view.TaskVersion != expectedVersion || len(view.Nodes) != 2 ||
			len(view.Edges) != 1 || view.Edges[0].To != "task:"+parent {
			t.Fatalf("inconsistent task version and dependency: %s, %v", Marshal(view), err)
		}
	}
	update := func() error {
		tx, err := writer.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec("UPDATE task_dependencies SET prerequisite_id=? WHERE task_id=? AND prerequisite_id=?", newInput.ID, task.ID, oldInput.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE tasks SET version=version+1 WHERE id=?", task.ID); err != nil {
			return err
		}
		return tx.Commit()
	}
	graphFixtureChange.Store(&update)
	during, err := s.CoordinatorTaskNeighborhood(grant, input)
	check(during, err, task.Version, oldInput.ID)
	if graphFixtureChange.Load() != nil {
		t.Fatal("SQLite did not commit the fixture change during projection")
	}
	after, err := s.CoordinatorTaskNeighborhood(grant, input)
	check(after, err, task.Version+1, newInput.ID)

	var replacement CoordinatorGrant
	replace := func() error {
		var err error
		replacement, err = writer.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 1)
		return err
	}
	graphFixtureChange.Store(&replace)
	stale, err := s.CoordinatorTaskNeighborhood(grant, input)
	if !errors.Is(err, core.ErrStaleVersion) || stale.Anchor != "" || len(stale.Nodes) != 0 || len(stale.Edges) != 0 ||
		replacement.Version != grant.Version+1 {
		t.Fatalf("grant replaced mid-read exposed the old projection: %s, %v", Marshal(stale), err)
	}
	current, err := s.CoordinatorTaskNeighborhood(replacement, input)
	check(current, err, task.Version+1, newInput.ID)
}

func TestTaskNeighborhoodShowsCurrentBlockerAndPriorAssignment(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	task, err := s.CoordinatorAdmitTask(grant, "recovery", "test recovery", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Model the settled durable records left after a generation is superseded.
	if _, err := s.db.Exec("UPDATE tasks SET generation=2 WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES ('prior-attempt',?,'prior-worker',1,'QUARANTINED',?)", task.ID, time.Now().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at,source)
		VALUES ('prior-claim',?,'prior-attempt',1,'TEST','CLAIM','PASS','sha256:old',?,'WORKER')`, task.ID, time.Now().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	condition := strings.Repeat("é", taskBlockerConditionBytes/2)
	if _, err := s.BlockTask(grant.ProjectID, task.ID, task.Version, "OPERATOR_HOLD", "private fixture note", condition); err != nil {
		t.Fatal(err)
	}
	child, err := s.CoordinatorAdmitTask(grant, "consumer", "consume approved input", "TEST", core.RoleImplementation, []string{task.ID})
	if err != nil {
		t.Fatal(err)
	}
	args := TaskNeighborhoodInput{TaskID: child.ID, Direction: "inputs"}
	view, err := s.CoordinatorTaskNeighborhood(grant, args)
	payload := Marshal(view)
	if err != nil || view.Truncated || len(view.Nodes) != 3 || view.Nodes[1].State != core.Blocked || view.Nodes[1].Blocker == nil ||
		view.Nodes[1].Blocker.Cause != "OPERATOR_HOLD" || view.Nodes[1].Blocker.UnblockCondition != condition ||
		view.Nodes[2].ID != "assignment:prior-attempt" || view.Nodes[2].Generation != 1 || !view.Nodes[2].PriorGeneration ||
		view.Nodes[2].State != "QUARANTINED" || strings.Contains(payload, "private fixture note") || strings.Contains(payload, "prior-claim") {
		t.Fatalf("graph lost the active release condition or misrepresented the past attempt: %s, %v", payload, err)
	}
	if _, err := s.UnblockTask(grant.ProjectID, task.ID, task.Version+1, "Fixture hold resolved"); err != nil {
		t.Fatal(err)
	}
	view, err = s.CoordinatorTaskNeighborhood(grant, args)
	if err != nil || len(view.Nodes) != 3 || view.Nodes[1].Blocker != nil || view.Nodes[1].State != core.Ready {
		t.Fatalf("resolved blocker remained in the graph: %s, %v", Marshal(view), err)
	}
}
