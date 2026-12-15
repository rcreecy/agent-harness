package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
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
	a := admit("interface")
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
	// Fault injection checks that a stored out-of-scope edge is never counted.
	if _, err := s.db.Exec("INSERT INTO task_dependencies VALUES (?,?)", d.ID, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if after := read(grant, input); len(after.Nodes) != 5 || strings.Contains(Marshal(after), foreign.ID) {
		t.Fatal("walk crossed the mission boundary")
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
	t.Logf("72 consumers, %d nodes, %d edges, %d JSON bytes, truncated=%t, five reads median=%s range=%s..%s",
		len(view.Nodes), len(view.Edges), len(prior), view.Truncated, elapsed[len(elapsed)/2], elapsed[0], elapsed[len(elapsed)-1])
	readOnly, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	if actual, err := readOnly.CoordinatorTaskNeighborhood(grant, bound); err != nil || Marshal(actual) != prior {
		t.Fatalf("read-only graph changed: %v", err)
	}
	var records int
	if err := s.db.QueryRow("SELECT count(*) FROM native_worker_provisions").Scan(&records); err != nil || records != 0 {
		t.Fatalf("graph allocated a worker: %d, %v", records, err)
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
