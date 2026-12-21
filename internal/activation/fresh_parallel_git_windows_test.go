package activation

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func checkFreshParallelGit(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver,
) {
	t.Helper()
	call := func(tool string, args any, result any) {
		t.Helper()
		if err := callProductiveCoordinator(ctx, control, tool, args, result); err != nil {
			t.Fatal(err)
		}
	}
	checkBudget := func(want int) {
		t.Helper()
		budget, err := db.CoordinatorNativeWorkerProvisionBudget(grant)
		if err != nil || budget.Used != want {
			t.Fatalf("expected %d native allocation attempts: %+v, %v", want, budget, err)
		}
	}
	plan := func(state string, count int) []store.FreshWorkItem {
		t.Helper()
		var view struct {
			Work store.FreshWork `json:"fresh_work"`
		}
		call("coordinator_context", map[string]string{}, &view)
		if view.Work.State != state || len(view.Work.Tasks) != count || view.Work.Truncated {
			t.Fatalf("expected %s with %d choices: %+v", state, count, view.Work)
		}
		return view.Work.Tasks
	}
	var policy struct{ Limit int }
	call("coordinator_set_concurrency", map[string]int{"expected_version": 1, "limit": 3}, &policy)
	if policy.Limit != 3 {
		t.Fatalf("could not establish three delegated slots: %+v", policy)
	}
	demand := store.CapacityDemand{OrdinaryWorkspaces: 3, RepairWorkspaces: 1, CaptureSnapshots: 3, ExecutionSlots: 3, Provisions: 7}
	var forecast store.CapacityPlan
	call("coordinator_capacity_plan", demand, &forecast)
	if forecast.Demand != demand || forecast.Ordinary.Remaining != 4 || forecast.CaptureSnapshots.Remaining != 4 ||
		forecast.ExecutionSlots.Remaining != 3 || forecast.Provisions.Remaining != 4 || len(forecast.Shortfalls) != 1 || forecast.Shortfalls[0] != "PROVISIONS" {
		t.Fatalf("pre-admission capacity forecast did not identify the required extra provision budget: %+v", forecast)
	}
	demand.OrdinaryWorkspaces = 4
	call("coordinator_capacity_plan", demand, &forecast)
	if len(forecast.Shortfalls) != 2 || forecast.Shortfalls[0] != "ORDINARY_WORKSPACES" || forecast.Shortfalls[1] != "PROVISIONS" {
		t.Fatalf("pre-admission forecast missed repair workspace contention: %+v", forecast)
	}
	checkBudget(0)
	t.Log("native MCP capacity forecast identified provision and repair-workspace shortfalls before any native allocation")
	var implementer, reviewer store.AgentDefinition
	call("coordinator_agent_publish", map[string]any{"name": "parallel-engineer", "expected_version": 0, "role": core.RoleImplementation,
		"description": "Fixture implementation specialist", "instructions": "Use only your assigned disposable worktree."}, &implementer)
	call("coordinator_agent_publish", map[string]any{"name": "parallel-reviewer", "expected_version": 0, "role": core.RoleReviewer,
		"description": "Fixture review specialist", "instructions": "Review the exact pinned revision."}, &reviewer)
	pins := map[string]store.AgentDefinitionRef{"implement": implementer.AgentDefinitionRef, "validate": reviewer.AgentDefinitionRef}
	type execution struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
		Generation  int
	}
	type lane struct {
		Workspace            store.Workspace
		Path, Contents, Hash string
		Launch               execution
	}
	lanes := make(map[string]*lane)
	for index := 1; index <= 4; index++ {
		name := fmt.Sprintf("parallel-lane-%d", index)
		item := &lane{Path: name + ".txt", Contents: fmt.Sprintf("Isolated parallel fixture lane %d.\n", index)}
		item.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(item.Contents)))
		var workstream store.Workstream
		call("coordinator_workstream_create", map[string]string{"request_id": name, "name": name, "objective": "Run a bounded independent Git task"}, &workstream)
		var workflow store.TeamDefinition
		call("coordinator_team_publish_reference", map[string]any{"name": name, "expected_version": 0, "reference": "software-development",
			"reference_version": 2, "agents_by_stage": pins, "artifact": store.TeamStageArtifact{Path: item.Path, ExpectedSHA256: item.Hash}}, &workflow)
		var team store.TeamInstance
		call("coordinator_team_instantiate", map[string]any{"request_id": name, "name": name, "definition_name": workflow.Name,
			"definition_version": workflow.Version, "objective": "Exercise distinct native workspace ownership", "workstream_id": workstream.ID}, &team)
		if len(team.Stages) != 2 || team.Stages[0].StageID != "implement" || team.Stages[1].State != core.Pending {
			t.Fatalf("unexpected development workflow admission: %+v", team)
		}
		call("coordinator_workspace_prepare", map[string]string{"request_id": name, "workstream_id": workstream.ID}, &item.Workspace)
		if item.Workspace.State != "READY" || item.Workspace.WorkstreamID != workstream.ID {
			t.Fatalf("workspace was not prepared in its lane: %+v", item.Workspace)
		}
		lanes[team.Stages[0].TaskID] = item
	}
	checkBudget(0)
	choices := plan("READY", 4)
	const launchTool = "coordinator_launch_fresh_writer"
	launchArgs := func(pick store.FreshWorkItem) map[string]any {
		return map[string]any{"task_id": pick.TaskID, "expected_version": pick.ExpectedVersion,
			"workspace_id": pick.PreparedWorkspaceID, "request_id": "launch-" + pick.TaskID}
	}
	sessions := make(map[string]bool)
	launch := func(pick store.FreshWorkItem) {
		t.Helper()
		item := lanes[pick.TaskID]
		if item == nil || pick.WorkspaceStrategy != "GIT_WORKTREE" || pick.Profile != implementer.AgentDefinitionRef ||
			pick.PreparedWorkspaceID != item.Workspace.ID || pick.WorkstreamID != item.Workspace.WorkstreamID {
			t.Fatalf("fresh planning lost the exact writer lane: %+v", pick)
		}
		call(launchTool, launchArgs(pick), &item.Launch)
		run := item.Launch
		if run.Reservation.State != store.NativeWorkerObserved || run.Turn == "" || run.Reservation.NativeSessionID == "" ||
			sessions[run.Reservation.NativeSessionID] {
			t.Fatalf("lane did not receive its own fresh native execution: %+v", run)
		}
		sessions[run.Reservation.NativeSessionID] = true
	}
	var latestAck time.Time
	for i := 0; i < 3; i++ {
		// Exercise one bounded dispatch cycle with a current plan before every
		// native mutation instead of relying on the initial cached choices.
		current := plan("READY", len(choices)-i)[0]
		if current.TaskID != choices[i].TaskID {
			t.Fatal("current dispatch plan changed independent lane order")
		}
		launch(current)
		latestAck = time.Now().UTC()
	}
	var unavailable execution
	if err := callProductiveCoordinator(ctx, control, launchTool, launchArgs(choices[3]), &unavailable); err == nil ||
		!strings.Contains(err.Error(), "assignment capacity exhausted") {
		t.Fatalf("fourth writer was not fenced at capacity: %+v, %v", unavailable, err)
	}
	plan("CAPACITY_EXHAUSTED", 0)
	checkBudget(3)
	inventory := func(want int) map[string]NativeAssignmentStatus {
		t.Helper()
		var result NativeAssignmentInventory
		call("coordinator_native_assignments", map[string]string{}, &result)
		if result.Truncated || len(result.Assignments) != want {
			t.Fatalf("expected %d exact assignment records: %+v", want, result)
		}
		items := make(map[string]NativeAssignmentStatus, want)
		for _, item := range result.Assignments {
			items[item.TaskID] = item
		}
		return items
	}
	checkActive := func(pick store.FreshWorkItem, item NativeAssignmentStatus, currentGrant bool) {
		t.Helper()
		l := lanes[pick.TaskID]
		if item.CurrentGrant != currentGrant || item.AssignmentID != l.Launch.Delivery["assignment_id"] ||
			item.WorkspaceID != l.Workspace.ID || item.TurnID != l.Launch.Turn || item.StartedTurnID != l.Launch.Turn ||
			item.WorkstreamID != l.Workspace.WorkstreamID || item.Profile != implementer.AgentDefinitionRef || item.ProfileStatus != "PINNED" ||
			item.Execution != "OBSERVED_ACTIVE" || item.TurnStatus != "inProgress" || item.ExecutionSlot != "HELD" {
			t.Fatalf("did not observe the original active writer for %s: %+v", pick.TaskID, item)
		}
	}
	observationStarted := time.Now().UTC()
	active := inventory(3)
	observationFinished := time.Now().UTC()
	for _, pick := range choices[:3] {
		checkActive(pick, active[pick.TaskID], true)
		checked, err := time.Parse(time.RFC3339Nano, active[pick.TaskID].CheckedAt)
		if err != nil || checked.Before(observationStarted) || checked.After(observationFinished) || observationStarted.Before(latestAck) {
			t.Fatalf("native overlap readback outside the bounded observation interval: %s %v", active[pick.TaskID].CheckedAt, err)
		}
	}
	t.Logf("coordinator grant %d observed three overlapping fresh Git turns %s, %s and %s in distinct workstreams; latest launch acknowledgement %s, all original turns independently active during inventory started %s finished %s",
		grant.Version, lanes[choices[0].TaskID].Launch.Turn, lanes[choices[1].TaskID].Launch.Turn, lanes[choices[2].TaskID].Launch.Turn, latestAck.Format(time.RFC3339Nano), observationStarted.Format(time.RFC3339Nano), observationFinished.Format(time.RFC3339Nano))

	first := lanes[choices[0].TaskID]
	run := first.Launch
	assignment := core.Assignment{ID: run.Delivery["assignment_id"], TaskID: choices[0].TaskID,
		SessionID: run.Reservation.NativeSessionID, Generation: run.Generation}
	stopCaptureFixtureTurn(t, ctx, grant, control, first.Workspace, run.Reservation.ID, assignment.SessionID, run.Turn, "coordinator_interrupt_writer")
	path := filepath.Join(first.Workspace.Directory, first.Path)
	if err := os.WriteFile(path, []byte(first.Contents), 0600); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{binding.Manifest.ProjectRoot, lanes[choices[1].TaskID].Workspace.Directory, lanes[choices[2].TaskID].Workspace.Directory} {
		if _, err := os.Lstat(filepath.Join(root, first.Path)); !os.IsNotExist(err) {
			t.Fatalf("isolated fixture output appeared outside its workspace: %s, %v", root, err)
		}
	}
	if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment,
		OutboxID: run.Delivery["outbox_id"], QueueID: run.Turn, Payload: "Fixture file after exact native turn quiescence",
		Kind: store.CommittedArtifactGate, Outcome: "UNKNOWN", Digest: "sha256:" + first.Hash}); err != nil {
		t.Fatal(err)
	}
	displaced := control
	grant = replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase,
		"--allow-workspace-capture", "--allow-writer-interruption", "--snapshot-reviewer-profile", grant.SnapshotReviewerProfile)
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var rejected NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, displaced, "coordinator_native_assignments", map[string]string{}, &rejected); err == nil {
		t.Fatal("displaced coordinator retained access to the parallel assignment inventory")
	}
	peer := lanes[choices[1].TaskID].Launch
	var denied store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", map[string]string{
		"reservation_id": peer.Reservation.ID, "turn_id": peer.Turn, "request_id": "interrupt-prior-writer-probe",
	}, &denied); err == nil || !strings.Contains(err.Error(), "outside the current runtime grant") {
		t.Fatalf("replacement grant did not fence prior writer interruption: %+v, %v", denied, err)
	}
	active = inventory(3)
	for _, pick := range choices[1:3] {
		checkActive(pick, active[pick.TaskID], false)
		run := lanes[pick.TaskID].Launch
		var recovered struct {
			Recovery string
			Turn     string `json:"started_turn_id"`
			Outbox   string `json:"outbox_id"`
		}
		call("coordinator_recover_fresh_execution", map[string]string{"reservation_id": run.Reservation.ID}, &recovered)
		if recovered.Recovery != "ALREADY_RECORDED" || recovered.Turn != run.Turn || recovered.Outbox != run.Delivery["outbox_id"] {
			t.Fatalf("replacement lost the prior writer receipt: %+v", recovered)
		}
	}
	if item := active[assignment.TaskID]; item.AssignmentID != assignment.ID || item.ExecutionSlot != "HELD" ||
		item.AssignmentState != "HANDOFF" || item.WorkspaceID != first.Workspace.ID {
		t.Fatalf("replacement lost first writer's handoff custody: %+v", item)
	}
	plan("CAPACITY_EXHAUSTED", 0)
	checkBudget(0)
	target, err := db.CommittedArtifactTarget(grant.ProjectID, assignment.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var capture store.WorkspaceArtifactCapture
	call("coordinator_workspace_capture_artifact", map[string]any{"workspace_id": first.Workspace.ID,
		"task_id": target.TaskID, "expected_version": target.Version}, &capture)
	if capture.State != "PRESERVED" || capture.SHA256 != first.Hash || capture.Revision == "" {
		t.Fatalf("first writer lost its exact fixture capture: %+v", capture)
	}
	next := plan("READY", 1)[0]
	if next.TaskID != choices[3].TaskID || next.PreparedWorkspaceID != choices[3].PreparedWorkspaceID {
		t.Fatalf("slot release did not preserve the waiting lane: %+v", next)
	}
	launch(next)
	active = inventory(4)
	for _, pick := range choices[1:3] {
		checkActive(pick, active[pick.TaskID], false)
	}
	checkActive(next, active[next.TaskID], true)
	settled := active[assignment.TaskID]
	if settled.ExecutionSlot != "RELEASED" || settled.SettledTurnID != run.Turn || settled.TaskState != core.Verifying ||
		settled.WorkspaceID != first.Workspace.ID {
		t.Fatalf("first writer lost custody or crossed its acceptance gate: %+v", settled)
	}
	checkBudget(1)
	t.Logf("capture %s released turn %s while retaining its pending artifact, and admitted fourth fresh turn %s alongside the two original peers",
		capture.Revision, run.Turn, lanes[next.TaskID].Launch.Turn)
}
