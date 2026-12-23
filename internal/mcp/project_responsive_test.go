package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func TestProjectResponsiveWorkerBarrier(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	digest := strings.Repeat("a", 64)
	parser, ta, err := db.AdmitCommittedArtifactTask("lab", "", "Parser", core.RoleImplementation, "parser.go", digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, tb, err := db.AdmitCommittedArtifactTask("lab", "", "Guide", core.RoleImplementation, "guide.md", digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, worker := range []string{"parser", "guide"} {
		if err := db.EnrollSessionForProjectRole(worker, "lab", core.RoleImplementation); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	grant, err := db.IssueCoordinatorGrant("lab", parser.MissionID, "coordinator", 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Project: "lab", Coordinator: &grant}
	a, oa, _, err := db.ClaimAndQueueTaskDirective(ta.ID, "parser", "lab", ta.Version, "original-parser")
	if err != nil {
		t.Fatal(err)
	}
	b, ob, _, err := db.ClaimAndQueueTaskDirective(tb.ID, "guide", "lab", tb.Version, "original-guide")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(ob, "guide-queue"); err != nil {
		t.Fatal(err)
	}
	handoff := func(as core.Assignment, outbox, queue string) (map[string]string, error) {
		return db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: "lab", Assignment: as, OutboxID: outbox, QueueID: queue, Payload: "synthetic handoff", Kind: "TEST", Outcome: "PASS", Digest: "sha256:claim"})
	}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	workerResult := make(chan error, 1)
	var once sync.Once
	defer func() { once.Do(func() { close(release) }); <-done }()
	go func() {
		defer close(done)
		close(started)
		<-release
		if err := db.SetOutboxSubmittedUnknown(oa, "parser-queue"); err != nil {
			workerResult <- err
			return
		}
		_, err := handoff(a, oa, "parser-queue")
		workerResult <- err
	}()
	<-started
	before := directorFixtureRows(t, db)
	reply := make(chan error, 1)
	go func() {
		_, err := s.dispatch("tools/call", json.RawMessage(`{"name":"coordinator_project_briefing","arguments":{}}`))
		if err != nil {
			reply <- err
			return
		}
		if projectDraftKind(true, "architecture", "", true) != "DISCUSSING" {
			reply <- errors.New("discussion became intent")
			return
		}
		_, err = s.dispatch("tools/call", json.RawMessage(`{"name":"coordinator_director_plan","arguments":{"outcome":"Architecture alternatives","exclusions":"No execution","deliverables":"comparison","success_criteria":"independent review","ordinary_workspaces":0,"repair_workspaces":0,"repair_allowance":0,"capture_snapshots":0,"execution_slots":0,"provisions":0}}`))
		reply <- err
	}()
	select {
	case err := <-reply:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("scoped read waited for worker")
	}
	select {
	case <-done:
		t.Fatal("worker finished before release")
	default:
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("status or planning changed rows")
	}
	t.Log("Worker barrier closed -> project status returned -> architecture discussion/draft returned -> worker still waiting.")
	// A late guide event is bound to its own original assignment/outbox even
	// while the conversation remains on parser.
	focus := ProjectFocus{Project: "lab", Mission: parser.MissionID, Topic: parser.MissionID, ScopeRevision: grant.Version, TopicRevision: 1}
	first, err := handoff(b, ob, "guide-queue")
	if err != nil {
		t.Fatal(err)
	}
	after := directorFixtureRows(t, db)
	second, err := handoff(b, ob, "guide-queue")
	if err != nil || store.Marshal(first) != store.Marshal(second) || after != directorFixtureRows(t, db) {
		t.Fatal("duplicate guide event changed outcome")
	}
	pstate, err := db.AssignmentTaskState("lab", a)
	if err != nil || pstate != core.Assigned {
		t.Fatal("guide event retargeted parser")
	}
	gstate, err := db.AssignmentTaskState("lab", b)
	if err != nil || gstate != core.Verifying || focus.Topic != parser.MissionID {
		t.Fatal("guide event not recorded on original assignment")
	}
	t.Log("Late guide handoff recorded once; parser topic and assigned custody preserved.")
	// Cancel the actual read's injected observation source while the worker
	// remains held. Native host request cancellation is still unqualified.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	observing, cancelled := make(chan struct{}), make(chan error, 1)
	cancelServer := &Server{Store: db, Project: "lab", Coordinator: &grant, InspectNativeAssignments: func(context.Context) (activation.NativeAssignmentInventory, error) {
		close(observing)
		<-ctx.Done()
		return activation.NativeAssignmentInventory{}, ctx.Err()
	}}
	go func() {
		view, err := cancelServer.readProjectBriefing(grant)
		if err == nil && (len(view.Missions) != 1 || !view.Missions[0].ActivityPartial ||
			view.Missions[0].DecisionCoverage != "PARTIAL" || view.Missions[0].Active != nil) {
			err = errors.New("cancelled observation reported complete coverage")
		}
		cancelled <- err
	}()
	select {
	case <-observing:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled observation did not begin")
	}
	cancel()
	select {
	case err := <-cancelled:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled read waited for worker")
	}
	if after != directorFixtureRows(t, db) {
		t.Fatal("cancellation altered durable work")
	}
	select {
	case <-done:
		t.Fatal("cancelled read released worker")
	default:
	}
	if err := db.EnrollSessionForProject("replacement", "lab"); err != nil {
		t.Fatal(err)
	}
	replacement, err := db.IssueCoordinatorGrant("lab", parser.MissionID, "replacement", grant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_project_briefing", map[string]any{}); err == nil {
		t.Fatal("displaced coordinator retained read")
	}
	s = &Server{Store: db, Project: "lab", Coordinator: &replacement}
	if state, err := db.AssignmentTaskState("lab", a); err != nil || state != core.Assigned {
		t.Fatal("replacement lost original ownership")
	}
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_project_briefing", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	once.Do(func() { close(release) })
	select {
	case err := <-workerResult:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("fixture worker release hung")
	}
	v, err := callCoordinatorTaskFixture(t, s, "coordinator_project_briefing", map[string]any{})
	if err != nil || !strings.Contains(store.Marshal(v), "\"VERIFYING\":1") {
		t.Fatalf("next scoped read %+v %v", v, err)
	}
	t.Log("Cancelled observation returned a partial project read before worker release; original worker released once; next scoped read reports VERIFYING, not accepted.")
}
