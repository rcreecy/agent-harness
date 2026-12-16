package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func checkNativeCoordinatorWorkspaceWriters(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, base string,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE") == "provision-budget" {
		checkNativeProvisionBudget(t, ctx, db, grant, control)
		return
	}
	if os.Getenv("AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE") == "1" || os.Getenv("AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE") == "1" {
		checkDirectoryWorkspaceThroughMCP(t, ctx, harness, git, binding, db, control, grant)
		return
	}
	parent := filepath.Join(filepath.Dir(binding.Manifest.ProjectRoot), "wt")
	prepareViaMCP := os.Getenv("AGENT_HARNESS_MXC_WORKTREE_PREPARATION_PROBE") == "1"
	captureSnapshot := os.Getenv(snapshotReviewerPolicyProbe) == "capture"
	if prepareViaMCP {
		checkUnusedWorktreeCleanupThroughMCP(t, ctx, control, db, grant, git)
	} else if !captureSnapshot {
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
	}
	type lane struct {
		workspace store.Workspace
		task      core.Task
		writer    store.NativeWorkerReservation
	}
	capacityProbe := os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE")
	laneCount := 2
	if capacityProbe == "adopted-pool" {
		laneCount = 4
	}
	lanes := make([]lane, laneCount)
	retirementProbe := os.Getenv("AGENT_HARNESS_MXC_RETIREMENT_PROBE") == "1"
	cleanupProbe := os.Getenv("AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE") == "1"
	for i := range lanes {
		var task core.Task
		workstreamID := ""
		if captureSnapshot && cleanupProbe && i == 0 {
			stream, err := db.CoordinatorCreateWorkstream(grant, "capture-source-stream", "Capture source", "Review the captured artifact in the same workstream")
			if err != nil {
				t.Fatal(err)
			}
			workstreamID = stream.ID
			definition, err := db.CoordinatorPublishTeamDefinition(grant, "capture-source", 0, []store.TeamStage{{
				ID: "implement", Objective: "Preserve an exact fixture artifact", Role: core.RoleImplementation, Gate: store.CommittedArtifactGate,
				Artifact: &store.TeamStageArtifact{Path: productiveArtifactPath, ExpectedSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(managedCleanupFixtureContent)))},
			}})
			if err != nil {
				t.Fatal(err)
			}
			team, err := db.CoordinatorInstantiateTeam(grant, "capture-source-team", store.TeamInstanceInput{
				Name: "capture-source", DefinitionName: definition.Name, DefinitionVersion: definition.Version,
				Objective: "Exercise exact captured workspace review", WorkstreamID: workstreamID,
			})
			if err != nil || len(team.Stages) != 1 {
				t.Fatalf("could not create the scoped capture task: %+v, %v", team, err)
			}
			task.ID, task.Version = team.Stages[0].TaskID, team.Stages[0].Version
		} else if cleanupProbe && i == 0 {
			_, task, err = db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, "Preserve an exact fixture artifact",
				core.RoleImplementation, productiveArtifactPath, fmt.Sprintf("%x", sha256.Sum256([]byte(managedCleanupFixtureContent))), nil)
		} else if capacityProbe == "held-slot" {
			var stream store.Workstream
			stream, err = db.CoordinatorCreateWorkstream(grant, fmt.Sprintf("fixture-lane-%d", i), fmt.Sprintf("Fixture lane %d", i), "Exercise independent dispatch")
			if err != nil {
				t.Fatal(err)
			}
			workstreamID = stream.ID
			task, err = db.CoordinatorAdmitTaskInWorkstream(grant, fmt.Sprintf("fixture-task-%d", i),
				"Inert workstream fixture", "TEST", core.RoleImplementation, nil, stream.ID)
		} else {
			_, task, err = db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Inert workspace route fixture", "TEST", core.RoleImplementation, nil)
		}
		if err != nil {
			t.Fatal(err)
		}
		current := &lanes[i]
		current.task = task
		request := fmt.Sprintf("worktree-lane-%d", i)
		if prepareViaMCP {
			prepareWorkspaceWriterFixtureThroughMCP(t, ctx, control, binding.Database, current.task, request, base, &current.workspace)
		} else {
			cmd := exec.CommandContext(ctx, harness, "workspace", "prepare", "--project-root", binding.Manifest.ProjectRoot,
				"--workspace-root", parent, "--mission", grant.MissionID, "--base", base, "--git", git, "--request-id", request, "--confirm")
			if workstreamID != "" {
				cmd.Args = append(cmd.Args, "--workstream", workstreamID)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || json.Unmarshal(out, &current.workspace) != nil || current.workspace.State != "READY" {
				t.Fatalf("worktree fixture could not be prepared: %q, %v", out, err)
			}
		}
		var preview struct {
			Cleanup string
			Version int
		}
		previewArgs := map[string]string{"workspace_id": current.workspace.ID}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_preview", previewArgs, &preview); err != nil ||
			preview.Cleanup != "ELIGIBLE" || preview.Version != current.workspace.Version {
			t.Fatalf("MCP did not preview the clean worktree: %+v, %v", preview, err)
		}
		args := map[string]any{"request_id": request, "workspace_id": current.workspace.ID, "task_id": task.ID, "expected_version": task.Version}
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", args, &current.writer); err != nil ||
			current.writer.State != "OBSERVED" || current.writer.WorkspaceID != current.workspace.ID || current.writer.NativeSessionID == "" {
			t.Fatalf("installed MCP did not observe workspace writer: %+v, %v", current.writer, err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_preview", previewArgs, &preview); err != nil ||
			preview.Cleanup != "NATIVE_WRITER_RETIREMENT_REQUIRED" || preview.Version != current.workspace.Version {
			t.Fatalf("MCP did not report the native writer obligation: %+v, %v", preview, err)
		}
		if prepareViaMCP {
			if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{
				"workspace_id": current.workspace.ID, "expected_version": preview.Version,
			}, nil); err == nil {
				t.Fatal("unused cleanup removed a workspace with an observed writer")
			}
		}
		writer, bound, err := db.NativeWriterWorkspace(grant, current.writer.NativeSessionID)
		if err != nil || !bound || writer.Workspace.ID != current.workspace.ID || writer.TaskID != task.ID {
			t.Fatalf("durable native route differs from writer workspace: %+v, %v", writer, err)
		}
		var replay store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", args, &replay); err != nil ||
			replay.ID != current.writer.ID || replay.NativeSessionID != current.writer.NativeSessionID || replay.Fresh {
			t.Fatalf("provisioning replay changed native identity: %+v, %v", replay, err)
		}
	}
	t.Log("cleanup previews reported clean worktrees, then the writer obligations, without changing their workspace versions")
	var storage struct {
		Workspaces []struct {
			ID           string `json:"workspace_id"`
			LogicalBytes int64  `json:"observed_regular_file_bytes"`
			FreeBytes    uint64 `json:"volume_free_bytes_available"`
		}
		Oldest string `json:"oldest_outstanding_workspace_id"`
	}
	const storageTool = "coordinator_workspace_storage"
	if err := callProductiveCoordinator(ctx, control, storageTool, map[string]string{"path": binding.Manifest.ProjectRoot}, nil); err == nil {
		t.Fatal("storage observation accepted a caller-supplied filesystem path")
	}
	if err := callProductiveCoordinator(ctx, control, storageTool, map[string]string{}, &storage); err != nil || len(storage.Workspaces) != len(lanes) || storage.Oldest == "" {
		t.Fatalf("worktree storage inventory: %+v, %v", storage, err)
	}
	for _, row := range storage.Workspaces {
		if row.ID == "" || row.LogicalBytes <= 0 || row.FreeBytes == 0 {
			t.Fatalf("missing worktree or volume observation: %+v", row)
		}
	}
	t.Logf("scoped storage inventory observed logical bytes and volume free space for %d registered worktrees", len(storage.Workspaces))
	if capacityProbe == "stale-slot" || capacityProbe == "held-slot" {
		checkNativeCapacityAfterStaleSlot(t, ctx, db, grant, control, lanes[0].task, lanes[1].task, lanes[0].writer.NativeSessionID,
			lanes[1].writer.NativeSessionID, lanes[0].workspace.WorkstreamID)
		return
	}
	if capacityProbe == "adopted-pool" {
		replacement := replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, "", "")
		fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(replacement.Version), true)
		for _, current := range lanes {
			adoptIdleWorkspaceWriter(t, ctx, fresh, current.writer)
		}
		var reviewTask core.Task
		for i := range store.NativeRouteTaskLimit + 1 {
			task, err := db.CoordinatorAdmitTask(replacement, fmt.Sprintf("review-independent-%d", i), "Observe the shared reviewer route", "TEST", core.RoleReviewer, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.CoordinatorSetTaskPriority(replacement, task.ID, task.Version, 8-i); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				reviewTask = task
			}
		}
		var reviewer store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, fresh, "coordinator_provision_reviewer", map[string]string{"request_id": "new-reviewer-after-adoption"}, &reviewer); err != nil ||
			reviewer.State != store.NativeWorkerObserved {
			t.Fatalf("replacement did not provision the independent reviewer: %+v, %v", reviewer, err)
		}
		var resourceView struct {
			Budget store.NativeWorkerProvisionBudget `json:"worker_provision_budget"`
		}
		if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &resourceView); err != nil ||
			resourceView.Budget != (store.NativeWorkerProvisionBudget{Limit: 4, Used: 1, Remaining: 3}) {
			t.Fatalf("adoption consumed fresh provisioning capacity: %+v, %v", resourceView, err)
		}
		const dispatchRequest = "dispatch-with-five-ready-workers"
		pools, err := db.MissionRuntimePools(replacement, dispatchRequest)
		if err != nil || len(pools) != len(lanes)+1 {
			t.Fatalf("replacement did not observe five eligible task routes: %v, %v", pools, err)
		}
		expected := map[string]bool{reviewer.NativeSessionID: true}
		for _, current := range lanes {
			expected[current.writer.NativeSessionID] = true
		}
		for _, pool := range pools {
			if len(pool) != 1 || !expected[pool[0]] {
				t.Fatalf("unexpected native worker in dispatch pools: %v", pools)
			}
			delete(expected, pool[0])
		}
		var outcome map[string]any
		if err := callProductiveCoordinator(ctx, fresh, "coordinator_reconcile", map[string]string{"request_id": dispatchRequest}, &outcome); err != nil {
			t.Fatalf("five available native routes blocked dispatch: %v", err)
		}
		assignment, _, queue := productiveTaskDispatch(t, outcome, reviewTask.ID, reviewer.NativeSessionID)
		if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
			snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
			t.Fatalf("unexpected ownership after independent reviewer dispatch: %+v, %v", snapshot.NativeDelivery, err)
		}
		t.Logf("replacement coordinator %s adopted four idle native writers, retained their routes despite a shared review backlog, and selected new reviewer assignment %s, queue %s",
			replacement.SessionID, assignment.ID, queue)
		t.Logf("coordinator provisioning budget used %d of %d attempts with %d remaining", resourceView.Budget.Used,
			resourceView.Budget.Limit, resourceView.Budget.Remaining)
		return
	}
	if capacityProbe == "1" || capacityProbe == "replacement" {
		checkWorkspaceArtifactCapacityContinuation(t, ctx, binding, db, grant, control, base,
			[]store.NativeWorkerReservation{lanes[0].writer, lanes[1].writer}, []core.Task{lanes[0].task, lanes[1].task},
			harness, git, capacityProbe == "replacement")
		return
	}
	if lanes[0].writer.NativeSessionID == lanes[1].writer.NativeSessionID {
		t.Fatal("independent workspaces shared native identity")
	}
	if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, lanes[1].task.ID,
		lanes[0].writer.NativeSessionID, lanes[1].task.Version, "cross-lane"); err == nil {
		t.Fatal("writer claimed another worktree's task")
	}
	first := &lanes[0]
	var priority struct{ Version int }
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_set_priority", map[string]any{
		"task_id": first.task.ID, "expected_version": first.task.Version, "priority": 8,
	}, &priority); err != nil || priority.Version != first.task.Version+1 {
		t.Fatalf("priority change failed: %+v, %v", priority, err)
	}
	var oldReplay store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{
		"request_id": "worktree-lane-0", "workspace_id": first.workspace.ID, "task_id": first.task.ID, "expected_version": first.task.Version,
	}, &oldReplay); err != nil || oldReplay.ID != first.writer.ID || oldReplay.Fresh {
		t.Fatalf("steering changed exact provisioning replay: %+v, %v", oldReplay, err)
	}
	cmd := exec.CommandContext(ctx, harness, "workspace", "retire", "--project-root", binding.Manifest.ProjectRoot,
		"--id", lanes[0].workspace.ID, "--git", git, "--confirm")
	if output, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("workspace with observed writer was retired: %q", output)
	}
	fence, err := db.WritableWorkerFenceExists(grant.ProjectID)
	if err != nil || fence {
		t.Fatal("worktree writers entered the primary checkout fence")
	}
	args := map[string]any{"request_id": "fill-worktree-capacity", "limit": 2}
	injector, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	if _, err := injector.Exec(`CREATE TRIGGER fixture_lose_capacity_response BEFORE UPDATE OF results ON mission_dispatch_batches
		WHEN OLD.request_id='fill-worktree-capacity' AND OLD.results='[]'
		BEGIN SELECT RAISE(ABORT,'fixture interrupts batch bookkeeping'); END`); err != nil {
		t.Fatal(err)
	}
	var batch store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &batch); err == nil {
		t.Fatal("capacity call ignored interrupted batch bookkeeping")
	}
	capacity, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || capacity.AssignmentCapacity["live_assignments"] != 1 || capacity.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatalf("interrupted batch did not retain exactly one native queue: %+v, %v", capacity.NativeDelivery, err)
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_lose_capacity_response`); err != nil {
		t.Fatal(err)
	}
	var inventory struct {
		Requests []store.UnfinishedCapacityRequest `json:"unfinished_capacity_requests"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &inventory); err != nil ||
		len(inventory.Requests) != 1 || inventory.Requests[0].RequestID != "fill-worktree-capacity" || inventory.Requests[0].Limit != 2 {
		t.Fatalf("interrupted capacity batch is not discoverable: %+v, %v", inventory, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &batch); err != nil ||
		len(batch.Results) != len(lanes) || batch.StopReason != "LIMIT_REACHED" {
		t.Fatalf("bounded fill did not submit both lanes: %+v, %v", batch, err)
	}
	var queues []string
	var assignments []core.Assignment
	var outboxes []string
	seen := map[string]bool{}
	for i, current := range lanes {
		assignment, outbox, queue := productiveTaskDispatch(t, batch.Results[i], current.task.ID, current.writer.NativeSessionID)
		assignment.Generation = 1
		assignments = append(assignments, assignment)
		outboxes = append(outboxes, outbox)
		if seen[current.task.ID] {
			t.Fatal("workspace task was dispatched twice")
		}
		seen[current.task.ID] = true
		queues = append(queues, queue)
		t.Logf("bound native writer %s to worktree %s and task %s, queue %s",
			current.writer.NativeSessionID, current.workspace.ID, current.task.ID, queue)
	}
	if queues[0] == queues[1] {
		t.Fatal("independent writers shared a queue acknowledgement")
	}
	capacity, err = db.ProjectSnapshot(grant.ProjectID)
	if err != nil || capacity.AssignmentCapacity["live_assignments"] != 2 || capacity.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 2 {
		t.Fatalf("capacity recovery duplicated or lost a dispatch: %+v, %v", capacity.NativeDelivery, err)
	}
	var replay store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &replay); err != nil ||
		store.Marshal(replay) != store.Marshal(batch) {
		t.Fatalf("capacity replay changed its slot outcomes: %+v, %v", replay, err)
	}
	var wait store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", map[string]any{"request_id": "capacity-full", "limit": 2}, &wait); err != nil ||
		len(wait.Results) != 1 || wait.StopReason != "MISSION_DECISION" {
		t.Fatalf("fresh request did not stop at occupied capacity: %+v, %v", wait, err)
	}
	t.Log("capacity recovery retained the first native receipt after a batch bookkeeping failure, filled one remaining slot and stopped a fresh request at capacity")
	// The private anonymous endpoint cannot run inference. Activating one
	// fixture Goal establishes a real native turn for interruption only.
	var goal struct{ Goal struct{ Status string } }
	target := lanes[0]
	request := map[string]string{"threadId": target.writer.NativeSessionID, "status": "active"}
	if err := control.call(ctx, "thread/goal/set", request, &goal); err != nil || goal.Goal.Status != "active" {
		t.Fatalf("could not start an inert workspace writer turn: %+v, %v", goal, err)
	}
	var active WorkerStatus
	for range 6 {
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": target.writer.ID}, &active); err != nil {
			t.Fatal(err)
		}
		if active.Observation != nil && active.Observation.Turn != nil && active.Observation.Turn.Status == "inProgress" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if active.Observation == nil || active.Observation.Turn == nil || active.Observation.Turn.Status != "inProgress" {
		t.Fatal("exact active workspace writer turn was not observed")
	}
	turn := active.Observation.Turn.ID
	pauseArgs := map[string]string{"reservation_id": target.writer.ID, "request_id": "workspace-goal-pause"}
	var paused, pauseReplay store.NativeGoalPauseAttempt
	if err := callProductiveCoordinator(ctx, control, "coordinator_pause_managed_writer_goal", pauseArgs, &paused); err != nil ||
		paused.State != "OBSERVED" || paused.Observation == nil || !paused.Observation.Attempted || paused.Observation.Goal == nil || paused.Observation.Goal.Status != "paused" || paused.Replayed {
		t.Fatalf("inert managed worker Goal did not pause through MCP: %+v, %v", paused, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_pause_managed_writer_goal", pauseArgs, &pauseReplay); err != nil ||
		pauseReplay.State != paused.State || !pauseReplay.Replayed || store.Marshal(pauseReplay.Observation) != store.Marshal(paused.Observation) {
		t.Fatalf("Goal pause replay changed its outcome: %+v, %v", pauseReplay, err)
	}
	t.Logf("paused managed writer Goal through coordinator MCP, exact request replayed for native writer %s", paused.SessionID)
	peer := lanes[1]
	peerBefore, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, peer.workspace.Directory, peer.writer.NativeSessionID)
	if err != nil || peerBefore.State != nativecontrol.Observed {
		t.Fatalf("peer runtime state unavailable: %+v, %v", peerBefore, err)
	}
	head := filepath.Join(binding.Manifest.ProjectRoot, ".git", "worktrees", target.workspace.ID, "HEAD")
	originalHead, err := os.ReadFile(head)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(head, []byte("ref: refs/heads/fixture-drift\n"), 0600); err != nil {
		t.Fatal(err)
	}
	drifted := true
	defer func() {
		if drifted {
			if err := os.WriteFile(head, originalHead, 0600); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := ValidateManagedWriterWorkspace(binding.Manifest, target.workspace, grant.WritableCodexProfile); err == nil {
		t.Fatal("drifted Git metadata still permits dispatch")
	}
	interruptArgs := map[string]string{"reservation_id": target.writer.ID, "turn_id": turn, "request_id": "workspace-turn-interrupt"}
	var result, repeat store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", interruptArgs, &result); err != nil ||
		result.State != "OBSERVED" || result.Observation == nil || result.Observation.TurnStatus != "interrupted" || result.Replayed {
		t.Fatalf("unexpected workspace writer interruption: %+v, %v", result, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", interruptArgs, &repeat); err != nil ||
		!repeat.Replayed || repeat.State != result.State || repeat.TurnID != result.TurnID {
		t.Fatalf("workspace writer interruption did not replay: %+v, %v", repeat, err)
	}
	peerAfter, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, peer.workspace.Directory, peer.writer.NativeSessionID)
	if err != nil || store.Marshal(peerBefore) != store.Marshal(peerAfter) {
		t.Fatalf("interruption changed peer runtime observation: before=%+v after=%+v, %v", peerBefore, peerAfter, err)
	}
	for i, assignment := range assignments {
		receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outboxes[i])
		if err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != queues[i] {
			t.Fatalf("interruption changed independently owned delivery: %+v, %v", receipt, err)
		}
		state, err := db.AssignmentTaskState(grant.ProjectID, assignment)
		if err != nil || state != core.Assigned {
			t.Fatalf("interruption changed independently owned assignment: %s, %v", state, err)
		}
	}
	t.Logf("interrupted managed writer %s turn %s in worktree %s despite Git HEAD drift, preserved both receipts and peer native state", target.writer.NativeSessionID, turn, target.workspace.ID)
	if retirementProbe {
		probeManagedWriterRetirementReadback(t, ctx, grant, target.writer.NativeSessionID, peer.writer.NativeSessionID, queues)
		if err := os.WriteFile(head, originalHead, 0600); err != nil {
			t.Fatal(err)
		}
		drifted = false
		checkRetireAcceptedManagedWriter(t, ctx, harness, git, binding, db, grant, control, target.writer, target.workspace, assignments[0], outboxes[0], queues[0], peer.writer, cleanupProbe)
	}
}

func checkDirectoryWorkspaceThroughMCP(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	db *store.Store, control *productiveTaskObserver, grant store.CoordinatorGrant,
) {
	t.Helper()
	strategy := "SCRATCH_DIRECTORY"
	if grant.AllowArtifactWorkspace {
		strategy = "ARTIFACT_DIRECTORY"
	}
	prepare := func(request string) store.Workspace {
		t.Helper()
		var w store.Workspace
		args := map[string]string{"request_id": request, "strategy": strategy}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", args, &w); err != nil ||
			w.State != "READY" || w.Strategy != strategy || w.AdminID == "" || filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot {
			t.Fatalf("scoped scratch preparation failed: %+v, %v", w, err)
		}
		return w
	}
	clean := prepare("scratch-clean")
	if replay := prepare("scratch-clean"); replay != clean {
		t.Fatalf("scratch reservation replay changed identity: %+v", replay)
	}
	var wrong store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "scratch-clean"}, &wrong); err == nil {
		t.Fatal("worktree preparation reused a scratch request")
	}
	dirty := prepare("scratch-dirty")
	marker := filepath.Join(dirty.Directory, "retain.txt")
	if err := os.WriteFile(marker, []byte("unpreserved"), 0600); err != nil {
		t.Fatal(err)
	}
	cleanup := func(w store.Workspace) store.Workspace {
		t.Helper()
		var result store.Workspace
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{
			"workspace_id": w.ID, "expected_version": w.Version,
		}, &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := cleanup(dirty); got.State != "QUARANTINED" || got.Attempts != 0 {
		t.Fatalf("scratch cleanup failed to preserve a populated directory: %+v", got)
	}
	var storage struct {
		Workspaces []struct {
			ID       string `json:"workspace_id"`
			Strategy string `json:"strategy"`
			Status   string `json:"storage_status"`
			Bytes    *int64 `json:"observed_regular_file_bytes"`
		}
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_storage", map[string]string{}, &storage); err != nil || len(storage.Workspaces) != 2 {
		t.Fatalf("directory storage inventory: %+v, %v", storage, err)
	}
	for _, row := range storage.Workspaces {
		want := int64(0)
		if row.ID == dirty.ID {
			want = 11
		} else if row.ID != clean.ID {
			t.Fatalf("unexpected directory: %+v", row)
		}
		if row.Strategy != strategy || row.Status != "OBSERVED_LOGICAL_BYTES" || row.Bytes == nil || *row.Bytes != want {
			t.Fatalf("directory storage measurement: %+v, expected %d", row, want)
		}
	}
	t.Logf("scoped MCP observed %s storage: empty peer 0 bytes and quarantined peer 11 bytes", strategy)
	if got := cleanup(clean); got.State != "REMOVED" || got.Attempts != 1 {
		t.Fatalf("scratch peer did not retire: %+v", got)
	}
	if _, err := os.Lstat(clean.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clean scratch directory remains: %v", err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "unpreserved" {
		t.Fatalf("scratch quarantine lost bytes: %q, %v", data, err)
	}
	t.Logf("scoped MCP prepared and removed empty %s %s once, preserving the populated peer %s in quarantine", strategy, clean.ID, dirty.ID)
	w := prepare("scratch-review")
	const cleanupPass = "coordinator_workspace_cleanup_pass"
	type cleanupPassItem struct {
		ID       string `json:"workspace_id"`
		State    string `json:"state"`
		Attempts int    `json:"cleanup_attempts"`
	}
	readCleanupPass := func(args store.UnsettledWorkspaceCleanupPass) []cleanupPassItem {
		t.Helper()
		var result struct{ Workspaces []cleanupPassItem }
		if err := callProductiveCoordinator(ctx, control, cleanupPass, args, &result); err != nil {
			t.Fatal(err)
		}
		return result.Workspaces
	}
	runCleanupPass := func(request string) []cleanupPassItem {
		return readCleanupPass(store.UnsettledWorkspaceCleanupPass{RequestID: request, Limit: 4})
	}
	if items := runCleanupPass("before-handoff"); len(items) != 0 {
		t.Fatalf("preserved cleanup selected a directory without a handoff: %+v", items)
	}
	admit := func(request, gate string) core.Task {
		t.Helper()
		var result struct {
			ID      string `json:"task_id"`
			Version int    `json:"admitted_version"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]string{
			"request_id": request, "objective": "Produce a bounded fixture report in the isolated scratch assignment", "required_gate": gate, "role": core.RoleImplementation,
		}, &result); err != nil || result.ID == "" || result.Version < 1 {
			t.Fatalf("scratch task admission failed: %+v, %v", result, err)
		}
		return core.Task{ID: result.ID, Version: result.Version}
	}
	provision := func(task core.Task, request string, result *store.NativeWorkerReservation) error {
		frame, err := control.requestFrame(ctx, "mcpServer/tool/call", map[string]any{
			"threadId": control.threadID, "server": "agent_harness_control", "tool": "coordinator_provision_workspace_writer",
			"arguments": map[string]any{"request_id": request, "workspace_id": w.ID, "task_id": task.ID, "expected_version": task.Version},
		})
		if err != nil {
			return err
		}
		if frame.Error != nil {
			return fmt.Errorf("scratch fixture MCP RPC error: %.600s", frame.Error)
		}
		var reply struct {
			IsError bool
			Content []struct{ Text string }
		}
		if json.Unmarshal(frame.Result, &reply) != nil || len(reply.Content) != 1 {
			return errors.New("scratch fixture MCP reply unconfirmed")
		}
		if reply.IsError {
			return fmt.Errorf("scratch fixture MCP error: %.600s", reply.Content[0].Text)
		}
		return json.Unmarshal([]byte(reply.Content[0].Text), result)
	}
	var worker store.NativeWorkerReservation
	if err := provision(admit("scratch-incorrect-gate", "TEST"), "scratch-incorrect-gate", &worker); err == nil {
		t.Fatal("scratch worker was offered a gate without durable submitted text")
	}
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var task core.Task
	if strategy == "ARTIFACT_DIRECTORY" {
		var definition store.TeamDefinition
		if err := callProductiveCoordinator(ctx, control, "coordinator_team_publish", map[string]any{
			"name": "directory-producer", "expected_version": 0, "stages": []store.TeamStage{{
				ID: "produce", Objective: "Preserve a bounded fixture file for independent review", Role: core.RoleImplementation, Gate: store.IndependentReviewGate,
			}},
		}, &definition); err != nil || definition.Version != 1 {
			t.Fatalf("producer team definition was not published: %+v, %v", definition, err)
		}
		var team store.TeamInstance
		if err := callProductiveCoordinator(ctx, control, "coordinator_team_instantiate", map[string]any{
			"request_id": "directory-produce", "name": "directory-producer", "definition_name": definition.Name, "definition_version": definition.Version,
			"objective": "Produce an accepted fixture file",
		}, &team); err != nil || len(team.Stages) != 1 || team.Stages[0].State != core.Ready {
			t.Fatalf("producer team could not be instantiated: %+v, %v", team, err)
		}
		task = core.Task{ID: team.Stages[0].TaskID, Version: team.Stages[0].Version}
		t.Logf("producer team %s owns artifact task %s", team.ID, task.ID)
	} else {
		task = admit("scratch-review", store.IndependentReviewGate)
	}
	if err := provision(task, "scratch-review", &worker); err != nil || worker.State != store.NativeWorkerObserved || worker.WorkspaceID != w.ID {
		t.Fatalf("scratch native provisioning failed: %+v, %v", worker, err)
	}
	if _, err := callScratchWorkspaceCleanup(ctx, control, w); err == nil {
		t.Fatal("scratch cleanup bypassed enrolled writer custody")
	}
	if _, err := db.CoordinatorSetTaskPriority(grant, task.ID, task.Version, 10); err != nil {
		t.Fatal(err)
	}
	var dispatch map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "dispatch-scratch-review"}, &dispatch); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, queue := productiveTaskDispatch(t, dispatch, task.ID, worker.NativeSessionID)
	assignment.Generation = 1
	delivery, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	capsule, _ := delivery["task_context"].(store.DirectiveTaskContext)
	if err != nil || capsule.WorkspaceStrategy != strategy ||
		(strategy == "ARTIFACT_DIRECTORY" && capsule.DeliverablePath != store.DirectoryDeliverableName) {
		t.Fatalf("scratch assignment lost strategy context: %+v, %v", capsule, err)
	}
	var active WorkerStatus
	for range 6 {
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": worker.ID}, &active); err != nil {
			t.Fatal(err)
		}
		if active.Observation != nil && active.Observation.Turn != nil && active.Observation.Turn.Status == "inProgress" {
			break
		}
	}
	if active.Observation == nil || active.Observation.Turn == nil || active.Observation.Turn.Status != "inProgress" {
		t.Fatal("inert scratch worker did not start an exact turn")
	}
	var stop store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", map[string]string{
		"reservation_id": worker.ID, "turn_id": active.Observation.Turn.ID, "request_id": "scratch-fixture-interrupt",
	}, &stop); err != nil || stop.State != "OBSERVED" {
		t.Fatalf("scratch worker interruption was unconfirmed: %+v, %v", stop, err)
	}
	reportText := "Durable directory fixture report."
	fileBytes := []byte{0, 4, 9, 13, 255}
	fileDigest := fmt.Sprintf("%x", sha256.Sum256(fileBytes))
	path := filepath.Join(w.Directory, store.DirectoryDeliverableName)
	if strategy == "ARTIFACT_DIRECTORY" {
		reportText += "\ndeliverable-sha256: " + fileDigest
		if err := os.WriteFile(path, fileBytes, 0600); err != nil {
			t.Fatal(err)
		}
	}
	input := store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment, OutboxID: outbox, QueueID: queue,
		Receipt: "sha256:fixture", Digest: "sha256:fixture", Kind: store.IndependentReviewGate, Outcome: "PASS", Payload: "Synthetic scratch report handoff"}
	if _, err := db.CompleteNativeHandoff(input); err == nil {
		t.Fatal("scratch handoff accepted PASS without preserving its text")
	}
	input.Digest, input.ReviewText = "", reportText
	receipt, err := db.CompleteNativeHandoff(input)
	if err != nil {
		t.Fatal(err)
	}
	id := receipt["evidence_id"]
	report, err := db.CoordinatorNativeReviewArtifact(grant, task.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	if strategy == "ARTIFACT_DIRECTORY" {
		replacement, fresh := replaceArtifactCoordinator(t, ctx, harness, git, binding, db, grant)
		var ignored store.DirectoryDeliverable
		captureArgs := map[string]any{"workspace_id": w.ID, "expected_version": w.Version, "sha256": fileDigest}
		if err := callProductiveCoordinator(ctx, control, "coordinator_capture_directory_deliverable", captureArgs, &ignored); err == nil {
			t.Fatal("displaced coordinator retained artifact capture authority")
		}
		grant, control = replacement, fresh
		var inventory struct {
			Pending []store.PendingNativeReview `json:"pending_native_reviews"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &inventory); err != nil ||
			len(inventory.Pending) != 1 || inventory.Pending[0].EvidenceID != id {
			t.Fatalf("replacement did not rediscover the pending report: %+v, %v", inventory, err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{"task_id": task.ID, "evidence_id": id}, &report); err != nil ||
			report.DirectoryCapture == nil || report.DirectoryCapture.WorkspaceID != w.ID || report.DirectoryCapture.WorkspaceVersion != w.Version ||
			report.DirectoryCapture.SHA256 != fileDigest || report.DirectoryCapture.WriterReservationID != worker.ID ||
			report.DirectoryPreservation != "CAPTURE_REQUIRED" || report.AssignmentID != assignment.ID || report.Generation != assignment.Generation {
			t.Fatalf("replacement did not recover the exact capture reference: %+v, %v", report, err)
		}
		routeDB, err := sql.Open("sqlite", binding.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer routeDB.Close()
		if _, err := routeDB.Exec("UPDATE evidence SET outcome='FAIL' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if _, err := db.DirectoryDeliverableWriter(grant, w.ID); err == nil {
			t.Fatal("directory capture preflight selected a failed report")
		}
		if _, err := routeDB.Exec("UPDATE evidence SET outcome='PASS' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
		if writer, err := db.DirectoryDeliverableWriter(grant, w.ID); err != nil || writer.SessionID != worker.NativeSessionID {
			t.Fatalf("directory capture preflight lost the passing report: %+v, %v", writer, err)
		}
		if _, err := routeDB.Exec("UPDATE workspace_writer_runtime_routes SET socket_path=? WHERE reservation_id=?", grant.NativeSocket+".fixture", worker.ID); err != nil {
			t.Fatal(err)
		}
		var mismatched store.NativeReviewArtifact
		if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{"task_id": task.ID, "evidence_id": id}, &mismatched); err != nil ||
			mismatched.DirectoryPreservation != "CAPTURE_REQUIRED" || mismatched.DirectoryCapture != nil {
			t.Fatalf("mismatched runtime route exposed capture authority: %+v, %v", mismatched, err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_capture_directory_deliverable", captureArgs, &ignored); err == nil {
			t.Fatal("current grant captured bytes from a mismatched recorded writer route")
		}
		if _, err := routeDB.Exec("UPDATE workspace_writer_runtime_routes SET socket_path=? WHERE reservation_id=?", grant.NativeSocket, worker.ID); err != nil {
			t.Fatal(err)
		}
		t.Logf("replacement coordinator %s grant %d recovered pending capture for workspace %s report %s and writer %s",
			grant.SessionID, grant.Version, w.ID, id, worker.ID)
	}
	var attester store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": "scratch-fixture-attester"}, &attester); err != nil ||
		attester.NativeSessionID == "" {
		t.Fatalf("distinct fixture attester unavailable: %+v, %v", attester, err)
	}
	if strategy == "ARTIFACT_DIRECTORY" {
		var held store.WorkerDispatchHold
		if err := callProductiveCoordinator(ctx, control, "coordinator_set_worker_dispatch_hold", map[string]any{
			"reservation_id": attester.ID, "expected_version": 0, "held": true,
		}, &held); err != nil || !held.Held {
			t.Fatalf("could not reserve the attester outside dispatch: %+v, %v", held, err)
		}
	}
	head, err := exec.CommandContext(ctx, git, "-C", binding.Manifest.ProjectRoot, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	revision := strings.TrimSpace(string(head))
	approve := func() ([]byte, error) {
		args := []string{"task", "approve-review", "--project-root", binding.Manifest.ProjectRoot, "--task", task.ID,
			"--expected-version", fmt.Sprint(report.Version), "--evidence", id, "--reviewer", attester.NativeSessionID, "--revision", revision,
			"--git", git, "--review-sha256", report.SHA256, "--submitted-artifact", "--explanation", "Disposable fixture approval", "--confirm"}
		if strategy == "ARTIFACT_DIRECTORY" {
			args = append(args, "--share-deliverable-with-dependents")
		}
		return exec.CommandContext(ctx, harness, args...).CombinedOutput()
	}
	if strategy == "ARTIFACT_DIRECTORY" {
		if output, err := approve(); err == nil || !strings.Contains(string(output), "requires its verified preserved file") {
			t.Fatalf("uncaptured artifact acceptance failure was unconfirmed: %s, %v", output, err)
		}
		capture := func(digest string) (store.DirectoryDeliverable, error) {
			var result store.DirectoryDeliverable
			err := callProductiveCoordinator(ctx, control, "coordinator_capture_directory_deliverable", map[string]any{
				"workspace_id": w.ID, "expected_version": w.Version, "sha256": digest,
			}, &result)
			return result, err
		}
		changed := []byte("new fixture bytes")
		if err := os.WriteFile(path, changed, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := capture(fmt.Sprintf("%x", sha256.Sum256(changed))); err == nil {
			t.Fatal("artifact capture accepted content different from the submitted report")
		}
		if err := os.WriteFile(path, fileBytes, 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := capture(fileDigest); err != nil || got.SHA256 != fileDigest || got.EvidenceID != id || got.Size != len(fileBytes) {
			t.Fatalf("artifact capture failed: %+v, %v", got, err)
		}
		readDecision := func(want string) {
			t.Helper()
			var submitted store.NativeReviewArtifact
			if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{"task_id": task.ID, "evidence_id": id}, &submitted); err != nil ||
				submitted.DirectoryPreservation != want || submitted.DecisionState != "AWAITING_OPERATOR_ATTESTATION" ||
				submitted.AssignmentID != assignment.ID || submitted.Generation != assignment.Generation || submitted.SHA256 != report.SHA256 {
				t.Fatalf("review decision readback expected %s: %+v, %v", want, submitted, err)
			}
		}
		readDecision("VERIFIED")
		inject, err := sql.Open("sqlite", binding.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer inject.Close()
		if _, err := inject.Exec(`UPDATE workspace_directory_deliverables SET body=? WHERE workspace_id=?`, []byte("different fixture data"), w.ID); err != nil {
			t.Fatal(err)
		}
		readDecision("UNCONFIRMED")
		if _, err := inject.Exec(`UPDATE workspace_directory_deliverables SET body=? WHERE workspace_id=?`, fileBytes, w.ID); err != nil {
			t.Fatal(err)
		}
		readDecision("VERIFIED")
		t.Logf("replacement review readback distinguished capture required, verified preservation and corrupted preservation for exact workspace %s and evidence %s", w.ID, id)
	}
	if output, err := approve(); err != nil {
		t.Fatalf("directory fixture attestation failed: %s, %v", output, err)
	}
	if _, err := callScratchWorkspaceCleanup(ctx, control, w); err == nil {
		t.Fatal("scratch cleanup bypassed native archive")
	}
	if items := runCleanupPass("before-archive"); len(items) != 0 {
		t.Fatalf("preserved cleanup selected a directory before native archive: %+v", items)
	}
	inject, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	const retireWriter = "coordinator_retire_completed_managed_writer"
	retireArgs := map[string]any{"reservation_id": worker.ID, "cleanup_workspace": true}
	type retirementResult struct {
		WorkerStatus
		Cleanup cleanupPassItem `json:"workspace_cleanup"`
	}
	wantArchive := "OBSERVED_ARCHIVED"
	if strategy == "ARTIFACT_DIRECTORY" {
		pinned, err := db.CoordinatorSetWorkspaceRetention(grant, w.ID, w.Version, true)
		if err != nil {
			t.Fatal(err)
		}
		var retained retirementResult
		if err := callProductiveCoordinator(ctx, control, retireWriter, retireArgs, &retained); err != nil || retained.Execution != wantArchive ||
			retained.Cleanup != (cleanupPassItem{ID: w.ID, State: "RETENTION_PINNED"}) {
			t.Fatalf("combined retirement bypassed retention or lost archive: %+v, %v", retained, err)
		}
		if _, err := db.CoordinatorSetWorkspaceRetention(grant, w.ID, pinned.Version, false); err != nil {
			t.Fatal(err)
		}
		wantArchive = "ARCHIVE_RECORDED"
		if _, err := inject.Exec("UPDATE native_review_artifacts SET body=? WHERE evidence_id=?", "corrupted fixture report", id); err != nil {
			t.Fatal(err)
		}
		var corrupt retirementResult
		if err := callProductiveCoordinator(ctx, control, retireWriter, retireArgs, &corrupt); err != nil || corrupt.Execution != wantArchive ||
			corrupt.Cleanup != (cleanupPassItem{ID: w.ID, State: "UNCONFIRMED"}) {
			t.Fatalf("combined retirement accepted corrupted retained bytes: %+v, %v", corrupt, err)
		}
		if items := runCleanupPass("corrupt-directory-report"); len(items) != 1 || items[0] != (cleanupPassItem{ID: w.ID, State: "UNCONFIRMED"}) {
			t.Fatalf("cleanup pass accepted corrupted retained bytes: %+v", items)
		}
		if _, err := os.Stat(w.Directory); err != nil {
			t.Fatalf("corrupted report did not fence the directory: %v", err)
		}
		if _, err := inject.Exec("UPDATE native_review_artifacts SET body=? WHERE evidence_id=?", reportText, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := inject.Exec(`CREATE TRIGGER interrupt_directory_cleanup BEFORE UPDATE OF state ON workspaces
		WHEN OLD.id='` + w.ID + `' AND NEW.state='REMOVED' BEGIN SELECT RAISE(ABORT,'interrupt directory cleanup'); END`); err != nil {
		t.Fatal(err)
	}
	var retired retirementResult
	if err := callProductiveCoordinator(ctx, control, retireWriter, retireArgs, &retired); err != nil || retired.Execution != wantArchive ||
		retired.Cleanup != (cleanupPassItem{ID: w.ID, State: "UNCONFIRMED"}) {
		t.Fatalf("combined retirement did not preserve archive across interrupted cleanup: %+v, %v", retired, err)
	}
	if _, err := os.Lstat(w.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("physical removal was not confirmed after interrupted bookkeeping: %v", err)
	}
	if _, err := inject.Exec(`DROP TRIGGER interrupt_directory_cleanup`); err != nil {
		t.Fatal(err)
	}
	// Put a present, otherwise removable peer first in the startup shortlist.
	peer := prepare("startup-pending-peer")
	if _, err := inject.Exec(`UPDATE workspaces SET state='CLEANUP_RETRY',cleanup_attempts=1,updated_at='2026-01-01T00:00:00Z' WHERE id=?`, peer.ID); err != nil {
		t.Fatal(err)
	}
	stillPresent, err := db.Workspace(grant.ProjectID, peer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := control.conn.CloseNow(); err != nil {
		t.Fatal(err)
	}
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var readback struct {
		Passes []store.UnsettledWorkspaceCleanupPass `json:"unsettled_workspace_cleanup_passes"`
		Status string                                `json:"unsettled_workspace_cleanup_passes_status"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &readback); err != nil {
		t.Fatalf("reconnected coordinator MCP did not start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, err := db.Workspace(grant.ProjectID, w.ID)
		if err == nil && current.State == "REMOVED" && current.Attempts == 1 {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("coordinator startup did not confirm exact directory absence: %+v, %v", current, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if current, err := db.Workspace(grant.ProjectID, peer.ID); err != nil || current != stillPresent {
		t.Fatalf("coordinator startup changed a still-present workspace obligation: %+v, %v", current, err)
	}
	if info, err := os.Lstat(peer.Directory); err != nil || !info.IsDir() {
		t.Fatalf("coordinator startup removed an existing peer directory: %v", err)
	}
	if found, err := os.ReadFile(marker); err != nil || string(found) != "unpreserved" {
		t.Fatalf("coordinator startup changed retained files: %q, %v", found, err)
	}
	readback.Passes = nil
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &readback); err != nil || len(readback.Passes) != 0 || readback.Status == "UNKNOWN" {
		t.Fatalf("coordinator still reports settled cleanup: %+v, %v", readback, err)
	}
	var replay retirementResult
	if err := callProductiveCoordinator(ctx, control, retireWriter, retireArgs, &replay); err != nil || replay.Execution != "ARCHIVE_RECORDED" ||
		replay.Cleanup != (cleanupPassItem{ID: w.ID, State: "REMOVED", Attempts: 1}) {
		t.Fatalf("combined retirement replay did not preserve the startup result: %+v, %v", replay, err)
	}
	if items := runCleanupPass("after-directory-removal"); len(items) != 0 {
		t.Fatalf("cleanup pass selected an already removed directory: %+v", items)
	}
	t.Logf("fresh coordinator MCP startup recorded absence for %s %s after interrupted finalization and one removal attempt, preserving pending peer %s", strategy, w.ID, peer.ID)
	t.Logf("managed writer %s combined operation recorded %s, reported interrupted cleanup separately and replayed one removal", worker.NativeSessionID, retired.Execution)
	if stored, err := db.CoordinatorNativeReviewArtifact(grant, task.ID, id); err != nil || stored.Text != reportText || stored.DecisionState != "ACCEPTANCE_RECORDED" {
		t.Fatalf("scratch cleanup lost the exact report: %+v, %v", stored, err)
	}
	if strategy == "ARTIFACT_DIRECTORY" {
		audit, err := sql.Open("sqlite", binding.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer audit.Close()
		var effects int
		if err := audit.QueryRow(`SELECT count(*) FROM events WHERE kind IN ('DIRECTORY_DELIVERABLE_PRESERVED','NATIVE_DIRECTORY_WRITER_ARCHIVE_DELEGATED','NATIVE_DIRECTORY_WRITER_ARCHIVE_CONFIRMED')
			AND json_extract(payload,'$.result.workspace_id')=? AND json_extract(payload,'$.result.coordinator_session_id')=?
			AND json_extract(payload,'$.result.grant_version')=?`, w.ID, grant.SessionID, grant.Version).Scan(&effects); err != nil || effects != 3 {
			t.Fatalf("replacement effects were not attributed once: %d, %v", effects, err)
		}
		var retained struct {
			Artifact store.DirectoryDeliverable
			Base64   string
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_read_directory_deliverable", map[string]string{"workspace_id": w.ID}, &retained); err != nil ||
			retained.Artifact.SHA256 != fileDigest || retained.Base64 != base64.StdEncoding.EncodeToString(fileBytes) {
			t.Fatalf("artifact directory cleanup lost the preserved file: %+v, %v", retained, err)
		}
		backup := filepath.Join(filepath.Dir(binding.Manifest.ProjectRoot), "deliverable-backup.db")
		restored := filepath.Join(filepath.Dir(binding.Manifest.ProjectRoot), "deliverable-restored.db")
		if err := db.Backup(backup); err != nil {
			t.Fatal(err)
		}
		if err := store.Restore(backup, restored); err != nil {
			t.Fatal(err)
		}
		reopened, err := store.OpenReadOnly(restored)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		if recovered, err := reopened.CoordinatorDirectoryDeliverable(grant, w.ID); err != nil || recovered.SHA256 != fileDigest ||
			base64.StdEncoding.EncodeToString(recovered.Body) != retained.Base64 {
			t.Fatalf("backup did not retain the exact directory file: %+v, %v", recovered, err)
		}
		checkDependentDirectoryRead(t, ctx, binding, db, grant, control, task.ID, w.ID, fileDigest, retained.Base64)
		t.Logf("artifact directory %s preserved and recovered binary digest %s after independently confirmed physical cleanup", w.ID, fileDigest)
	}
	t.Logf("%s %s bound native worker %s to exact turn %s and queue %s. Fixture handoff %s survived independently confirmed archive and physical removal.",
		strategy, w.ID, worker.NativeSessionID, active.Observation.Turn.ID, queue, id)
}

func checkDependentDirectoryRead(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, source, workspace, digest, encoded string,
) {
	t.Helper()
	try := func(request string, deps []string, expected bool) {
		t.Helper()
		var team store.TeamInstance
		if err := callProductiveCoordinator(ctx, control, "coordinator_team_instantiate", map[string]any{
			"request_id": request, "name": request, "definition_name": "directory-reader", "definition_version": 1,
			"objective": "Read one accepted fixture dependency", "prerequisites": deps,
		}, &team); err != nil || len(team.Stages) != 1 || team.Stages[0].State != core.Ready {
			t.Fatalf("downstream team did not become eligible: %+v, %v", team, err)
		}
		taskID := team.Stages[0].TaskID
		var worker store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": request}, &worker); err != nil || worker.NativeSessionID == "" {
			t.Fatalf("consumer native session unavailable: %+v, %v", worker, err)
		}
		client, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, true)
		if err != nil {
			t.Fatal(err)
		}
		defer client.conn.CloseNow()
		client.threadID = worker.NativeSessionID
		if err := client.attach(ctx, binding.Manifest.ProjectRoot); err != nil {
			t.Fatal(err)
		}
		var dispatch, replay map[string]any
		arguments := map[string]string{"request_id": "dispatch-" + request}
		if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", arguments, &dispatch); err != nil {
			t.Fatal(err)
		}
		assignment, outbox, queue := productiveTaskDispatch(t, dispatch, taskID, worker.NativeSessionID)
		assignment.Generation = 1
		if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", arguments, &replay); err != nil {
			t.Fatal(err)
		}
		recovered, priorOutbox, priorQueue := productiveTaskDispatch(t, replay, taskID, worker.NativeSessionID)
		if recovered.ID != assignment.ID || priorOutbox != outbox || priorQueue != queue {
			t.Fatal("replayed dispatch did not retain the exact native queue receipt")
		}
		args := map[string]string{"project_id": grant.ProjectID, "task_id": taskID, "assignment_id": assignment.ID,
			"session_id": worker.NativeSessionID, "generation": fmt.Sprint(assignment.Generation), "outbox_id": outbox}
		var response struct {
			TaskContext store.DirectiveTaskContext `json:"task_context"`
			Queue       string                     `json:"queued_message_id"`
		}
		if err := callProductiveMCP(ctx, client, "agent_harness", "task_delivery_status", args, &response); err != nil || response.Queue != queue {
			t.Fatalf("consumer native queue acknowledgement missing from worker readback: %+v, %v", response, err)
		}
		if expected && (len(response.TaskContext.Prerequisites) != 1 || response.TaskContext.Prerequisites[0].Deliverable == nil ||
			response.TaskContext.Prerequisites[0].Deliverable.ID != workspace) {
			t.Fatalf("dependent context missed its approved deliverable: %+v", response)
		}
		args["prerequisite_deliverable_id"] = workspace
		if expected {
			wrong := assignment
			wrong.Generation++
			if _, err := db.ReadSharedDirectoryDeliverable(grant.ProjectID, wrong, outbox, workspace); err == nil {
				t.Fatal("stale generation read shared deliverable")
			}
			if _, err := db.ReadSharedDirectoryDeliverable(grant.ProjectID, assignment, "unrelated-outbox", workspace); err == nil {
				t.Fatal("wrong outbox read shared deliverable")
			}
		}
		var result store.SharedDirectoryDeliverable
		err = callProductiveMCP(ctx, client, "agent_harness", "task_delivery_status", args, &result)
		if expected && (err != nil || result.TaskID != source || result.SHA256 != digest || result.Base64 != encoded) {
			t.Fatalf("dependent lost exact approved bytes: %+v, %v", result, err)
		}
		if !expected && (err == nil || !strings.Contains(err.Error(), "deliverable is not shared with this exact dependent assignment")) {
			t.Fatalf("unrelated assignment denial was unconfirmed: %v", err)
		}
		if expected {
			inject, err := sql.Open("sqlite", binding.Database)
			if err != nil {
				t.Fatal(err)
			}
			defer inject.Close()
			if _, err := inject.Exec(`UPDATE events SET payload=json_remove(payload,'$.shared_deliverable_workspace_id')
				WHERE kind='REVIEW_ATTESTED' AND task_id=?`, source); err != nil {
				t.Fatal(err)
			}
			if err := callProductiveMCP(ctx, client, "agent_harness", "task_delivery_status", args, &result); err == nil {
				t.Fatal("direct dependency exposed a file without explicit sharing")
			}
			if _, err := inject.Exec(`UPDATE events SET payload=json_set(payload,'$.shared_deliverable_workspace_id',?)
				WHERE kind='REVIEW_ATTESTED' AND task_id=?`, workspace, source); err != nil {
				t.Fatal(err)
			}
			if _, err := inject.Exec("UPDATE workspace_directory_deliverables SET body=? WHERE workspace_id=?", []byte("corrupt fixture bytes"), workspace); err != nil {
				t.Fatal(err)
			}
			if err := callProductiveMCP(ctx, client, "agent_harness", "task_delivery_status", args, &result); err == nil {
				t.Fatal("dependent received corrupted preserved bytes")
			}
			original, err := base64.StdEncoding.DecodeString(encoded)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := inject.Exec("UPDATE workspace_directory_deliverables SET body=? WHERE workspace_id=?", original, workspace); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("Codex acknowledged queue %s for consumer team %s task %s session %s, and dispatch replay retained its receipt", queue, team.ID, taskID, worker.NativeSessionID)
	}
	var definition store.TeamDefinition
	if err := callProductiveCoordinator(ctx, control, "coordinator_team_publish", map[string]any{
		"name": "directory-reader", "expected_version": 0, "stages": []store.TeamStage{{
			ID: "read", Objective: "Use the shared file as an input to independent review", Role: core.RoleReviewer, Gate: store.IndependentReviewGate,
		}},
	}, &definition); err != nil || definition.Version != 1 {
		t.Fatalf("downstream team definition was not published: %+v, %v", definition, err)
	}
	try("directory-direct-dependent", []string{source}, true)
	try("directory-unrelated", nil, false)
	t.Logf("native worker MCP delivered exact accepted file %s to a direct dependent after removal and denied an unrelated assignment", workspace)
}

func replaceArtifactCoordinator(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, extraGrantArgs ...string,
) (store.CoordinatorGrant, *productiveTaskObserver) {
	t.Helper()
	root := binding.Manifest.ProjectRoot
	native, err := nativecontrol.ProvisionPaused(ctx, grant.NativeSocket, root)
	if err != nil || native.State != nativecontrol.Observed || native.ThreadID == grant.SessionID {
		t.Fatalf("artifact replacement identity was not observed: %+v, %v", native, err)
	}
	enrollment, err := SelfEnroll(binding.Manifest, native.ThreadID, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(binding.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	current, err := BindCoordinator(root)
	if err != nil {
		t.Fatal(err)
	}
	// The anonymous lab supplies the same activation prerequisites used at
	// its initial setup. Real coordinator enrollment invalidates both canaries.
	current.Manifest.DispatchMode = "ACTIVE"
	current.Manifest.CanaryVerified, current.Manifest.TaskCanaryVerified = true, true
	current.Manifest.NativeDelivery, current.Manifest.Scheduler = "PASS", "PASS"
	if err := writeManifest(filepath.Join(current.Manifest.StateRoot, "manifest.json"), current.Manifest); err != nil {
		t.Fatal(err)
	}
	version, err := db.CoordinatorGrant(grant.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	var issued struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	args := []string{"coordinator", "enable", "--project-root", root, "--mission", grant.MissionID,
		"--expected-version", fmt.Sprint(version.Version), "--max-concurrency", fmt.Sprint(grant.MaxConcurrency), "--dispatch-codex", grant.CodexExecutable,
		"--worker-socket", grant.NativeSocket, "--writable-worker-profile", grant.WritableCodexProfile, "--workspace-writers", "--artifact-git", git,
		"--workspace-pool", grant.WorkspacePrepareRoot, "--workspace-base", grant.WorkspacePrepareBase, "--allow-artifact-workspace",
		"--allow-managed-writer-retirement", "--allow-workspace-cleanup", "--confirm"}
	out, err := exec.CommandContext(ctx, harness, append(args, extraGrantArgs...)...).CombinedOutput()
	if err != nil || json.Unmarshal(out, &issued) != nil || issued.Grant.SessionID != native.ThreadID {
		t.Fatalf("artifact replacement grant failed: %s, %v", out, err)
	}
	return issued.Grant, connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, issued.Workspace, true)
}

func callScratchWorkspaceCleanup(ctx context.Context, control *productiveTaskObserver, w store.Workspace) (store.Workspace, error) {
	var result store.Workspace
	err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{"workspace_id": w.ID, "expected_version": w.Version}, &result)
	return result, err
}

func checkUnusedWorktreeCleanupThroughMCP(t *testing.T, ctx context.Context, control *productiveTaskObserver, db *store.Store, grant store.CoordinatorGrant, git string) {
	t.Helper()
	var w store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare",
		map[string]string{"request_id": "unused-worktree"}, &w); err != nil || w.State != "READY" {
		t.Fatalf("unused worktree preparation = %+v, %v", w, err)
	}
	args := map[string]any{"workspace_id": w.ID}
	var preview struct {
		Cleanup string
		Version int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_preview", args, &preview); err != nil || preview.Cleanup != "ELIGIBLE" {
		t.Fatalf("unused worktree preview = %+v, %v", preview, err)
	}
	const cleanup = "coordinator_workspace_cleanup"
	const retention = "coordinator_workspace_set_retention"
	var pin struct {
		Version int
		Pinned  bool `json:"retention_pinned"`
	}
	if err := callProductiveCoordinator(ctx, control, retention, map[string]any{
		"workspace_id": w.ID, "expected_version": preview.Version, "pinned": true,
	}, &pin); err != nil || !pin.Pinned || pin.Version != preview.Version+1 {
		t.Fatalf("unused worktree retention pin = %+v, %v", pin, err)
	}
	args["expected_version"] = pin.Version
	if err := callProductiveCoordinator(ctx, control, cleanup, args, nil); err == nil {
		t.Fatal("cleanup removed a pinned worktree")
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_preview", map[string]string{"workspace_id": w.ID}, &preview); err != nil || preview.Cleanup != "RETENTION_PINNED" {
		t.Fatalf("pinned worktree preview = %+v, %v", preview, err)
	}
	if err := callProductiveCoordinator(ctx, control, retention, map[string]any{
		"workspace_id": w.ID, "expected_version": preview.Version, "pinned": false,
	}, &pin); err != nil || pin.Pinned || pin.Version != preview.Version+1 {
		t.Fatalf("unused worktree retention release = %+v, %v", pin, err)
	}
	w, err := db.Workspace(grant.ProjectID, w.ID)
	if err != nil || w.Pinned || w.Version != pin.Version {
		t.Fatalf("unused worktree retention readback = %+v, %v", w, err)
	}
	preview.Version = w.Version
	t.Logf("MCP pin fenced cleanup on worktree %s until explicit release at version %d", w.ID, w.Version)
	args["expected_version"] = preview.Version + 1
	if err := callProductiveCoordinator(ctx, control, cleanup, args, nil); err == nil {
		t.Fatal("unused cleanup accepted a stale workspace version")
	}
	args["expected_version"] = preview.Version
	withMissingWorktreeBlob(t, ctx, git, w, productiveArtifactPath, func() {
		if err := callProductiveCoordinator(ctx, control, cleanup, args, nil); err == nil {
			t.Fatalf("unused cleanup failed to protect the only remaining blob: %v", err)
		}
		if recorded, err := db.Workspace(grant.ProjectID, w.ID); err != nil || recorded != w {
			t.Fatalf("unreadable blob changed workspace state: %+v, %v", recorded, err)
		}
	})
	var result struct{ State string }
	if err := callProductiveCoordinator(ctx, control, cleanup, args, &result); err != nil || result.State != "REMOVED" {
		t.Fatalf("unused worktree cleanup = %+v, %v", result, err)
	}
	if err := callProductiveCoordinator(ctx, control, cleanup, args, &result); err != nil || result.State != "REMOVED" {
		t.Fatalf("unused worktree cleanup replay = %+v, %v", result, err)
	}
	recorded, err := db.Workspace(grant.ProjectID, w.ID)
	if err != nil || recorded.State != "REMOVED" || recorded.Attempts != 1 {
		t.Fatalf("unused cleanup durable state = %+v, %v", recorded, err)
	}
	for _, path := range []string{w.Directory, filepath.Join(w.Repository, ".git", "worktrees", w.AdminID)} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("removed workspace resource still exists: %s, %v", path, err)
		}
	}
	var history store.WorkspaceHistory
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_history", map[string]string{"workspace_id": w.ID}, &history); err != nil ||
		history.State != "REMOVED" || history.Attempts != 1 || len(history.Events) != 7 || history.Events[0].To != "REMOVED" ||
		history.Events[0].CleanupAttempts == nil || *history.Events[0].CleanupAttempts != 1 ||
		history.Events[3].Pinned == nil || !*history.Events[3].Pinned {
		t.Fatalf("removed worktree history = %+v, %v", history, err)
	}
	t.Logf("MCP read %d retained events after removal of worktree %s", len(history.Events), w.ID)
	t.Logf("MCP retired unused worktree %s with one attempt and verified both directory and Git registration absence", w.ID)
}

func prepareWorkspaceWriterFixtureThroughMCP(t *testing.T, ctx context.Context, control *productiveTaskObserver, database string,
	task core.Task, request, base string, workspace *store.Workspace,
) {
	t.Helper()
	const tool = "coordinator_workspace_prepare"
	if err := callProductiveCoordinator(ctx, control, tool, map[string]string{"request_id": request, "base_revision": base}, workspace); err == nil {
		t.Fatal("preparation allowed a caller-selected revision")
	}
	args := map[string]string{"request_id": request}
	if request == "worktree-lane-0" {
		injector, err := sql.Open("sqlite", database)
		if err != nil {
			t.Fatal(err)
		}
		defer injector.Close()
		if _, err := injector.Exec(`CREATE TRIGGER fixture_worktree_prepare_loss BEFORE UPDATE OF state ON workspaces
			WHEN NEW.state='READY' BEGIN SELECT RAISE(ABORT,'fixture interrupts provisioning finalization'); END`); err != nil {
			t.Fatal(err)
		}
		if err := callProductiveCoordinator(ctx, control, tool, args, workspace); err == nil {
			t.Fatal("MCP ignored interrupted workspace finalization")
		}
		if _, err := injector.Exec(`DROP TRIGGER fixture_worktree_prepare_loss`); err != nil {
			t.Fatal(err)
		}
	}
	if err := callProductiveCoordinator(ctx, control, tool, args, workspace); err != nil || workspace.State != "READY" ||
		workspace.AdminID != workspace.ID || workspace.BaseRevision != base || workspace.MissionID != task.MissionID {
		t.Fatalf("scoped MCP could not prepare worktree: %+v, %v", *workspace, err)
	}
	var replay store.Workspace
	if err := callProductiveCoordinator(ctx, control, tool, args, &replay); err != nil || replay != *workspace {
		t.Fatalf("workspace preparation replay changed its identity: %+v, %v", replay, err)
	}
	t.Logf("MCP prepared worktree %s at %s and replay recovered the same registration", workspace.ID, workspace.BaseRevision)
}

func checkWorkspaceArtifactCapacityContinuation(t *testing.T, ctx context.Context, binding CoordinatorBinding,
	db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver, revision string,
	writers []store.NativeWorkerReservation, tasks []core.Task, harness, git string, replace bool,
) {
	t.Helper()
	// A fixture handoff stands in for prior productive execution. The two
	// real worktree workers remain unassigned until the acceptance call.
	const artifact = "Agent Harness independent committed evidence fixture\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(artifact)))
	_, task, err := db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, "Verify before filling capacity",
		core.RoleReviewer, productiveArtifactPath, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	const reviewer = "fixture-capacity-reviewer"
	if err := db.EnrollSessionForProjectRole(reviewer, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	a, err := db.ClaimIdempotentForProject(task.ID, grant.ProjectID, reviewer, task.Version, "fixture-capacity-handoff")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CheckpointForSession(grant.ProjectID, a, "fixture capacity handoff"); err != nil {
		t.Fatal(err)
	}
	target, err := db.CoordinatorCommittedArtifactTarget(grant, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	injector, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	fault := `BEFORE UPDATE OF results ON mission_dispatch_batches WHEN OLD.request_id LIKE 'artifact-capacity-%' AND OLD.results='[]'`
	firstReceipts := 1
	if replace {
		fault = `BEFORE INSERT ON mission_dispatch_batches WHEN NEW.request_id LIKE 'artifact-capacity-%'`
		firstReceipts = 0
	}
	if _, err := injector.Exec(`CREATE TRIGGER fixture_interrupt_accepted_batch ` + fault +
		` BEGIN SELECT RAISE(ABORT,'fixture interrupts accepted capacity bookkeeping'); END`); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"task_id": task.ID, "expected_version": target.Version, "revision": revision}
	const operation = "coordinator_verify_and_continue"
	var response struct {
		Status     string `json:"continuation_status"`
		Request    string `json:"continuation_request_id"`
		Acceptance map[string]any
		Batch      store.MissionDispatchBatch `json:"capacity_batch"`
	}
	if err := callProductiveCoordinator(ctx, control, operation, args, &response); err != nil || response.Status != "UNCONFIRMED" ||
		!store.IsArtifactCapacityRequest(response.Request) || response.Acceptance["state"] != core.Accepted {
		t.Fatalf("interrupted continuation lost independent acceptance: %+v, %v", response, err)
	}
	readBack, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || readBack.AssignmentCapacity["live_assignments"] != firstReceipts || readBack.NativeDelivery.States["SUBMITTED_UNKNOWN"] != firstReceipts {
		t.Fatalf("fault left an unexpected number of native receipts: %+v, %v", readBack.NativeDelivery, err)
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_interrupt_accepted_batch`); err != nil {
		t.Fatal(err)
	}
	if replace {
		grant = replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, "", "")
		if err := callProductiveCoordinator(ctx, control, operation, args, nil); err == nil {
			t.Fatal("displaced grant retained artifact continuation authority")
		}
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var inventory struct {
		Pending    []store.PendingArtifactContinuation `json:"pending_artifact_continuations"`
		Standalone []store.UnfinishedCapacityRequest   `json:"unfinished_capacity_requests"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &inventory); err != nil ||
		len(inventory.Pending) != 1 || inventory.Pending[0].TaskID != task.ID || inventory.Pending[0].CapacityLimit != grant.MaxConcurrency ||
		inventory.Pending[0].UnstartedPriorGrant != replace || len(inventory.Standalone) != 0 {
		t.Fatalf("fresh connection lost pending accepted capacity: %+v, %v", inventory, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_fill_capacity", map[string]any{"request_id": response.Request, "limit": grant.MaxConcurrency}, nil); err == nil {
		t.Fatal("generic capacity tool accepted a reserved artifact continuation key")
	}
	if replace {
		for _, writer := range writers {
			adoptIdleWorkspaceWriter(t, ctx, fresh, writer)
		}
	}
	originalRequest, originalEvidence := response.Request, response.Acceptance["evidence_id"]
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &response); err != nil || response.Status != "RECORDED" || len(response.Batch.Results) != 3 ||
		response.Request != originalRequest || response.Acceptance["evidence_id"] != originalEvidence {
		t.Fatalf("one acceptance replay did not fill both independent slots: %+v, %v", response, err)
	}
	queues := make(map[string]bool)
	queuedTasks := make(map[string]bool)
	for _, slot := range response.Batch.Results[:2] {
		var matched bool
		decision, _ := slot["decision"].(map[string]any)
		for i, task := range tasks {
			if decision["task_id"] == task.ID {
				_, _, queue := productiveTaskDispatch(t, slot, task.ID, writers[i].NativeSessionID)
				if queues[queue] || queuedTasks[task.ID] {
					t.Fatal("acceptance replay duplicated a native queue receipt or task")
				}
				queues[queue], matched = true, true
				queuedTasks[task.ID] = true
				t.Logf("coordinator %s grant %d recovered task %s queue %s", grant.SessionID, grant.Version, task.ID, queue)
			}
		}
		if !matched {
			t.Fatalf("capacity selected a different task: %+v", decision)
		}
	}
	first := store.Marshal(response)
	if err := callProductiveCoordinator(ctx, fresh, operation, args, &response); err != nil || store.Marshal(response) != first {
		t.Fatalf("accepted capacity replay changed its durable results: %+v, %v", response, err)
	}
	inventory.Pending = nil
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]any{}, &inventory); err != nil || len(inventory.Pending) != 0 {
		t.Fatalf("finished batch remained pending: %+v, %v", inventory, err)
	}
	readBack, err = db.ProjectSnapshot(grant.ProjectID)
	if err != nil || readBack.AssignmentCapacity["live_assignments"] != 2 || readBack.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 2 {
		t.Fatalf("accepted continuation did not retain exactly two assignments and receipts: %+v, %v", readBack.NativeDelivery, err)
	}
	t.Logf("accepted artifact %s, replayed %s, and observed two distinct native queue acknowledgements", response.Acceptance["evidence_id"], response.Request)
}

func checkNativeCapacityAfterStaleSlot(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, selected, peer core.Task, selectedWorker, peerWorker, workstream string,
) {
	t.Helper()
	const request = "fixture-interrupt-before-claim"
	pin := func(task core.Task, priority int) int {
		t.Helper()
		var result struct{ Version int }
		if err := callProductiveCoordinator(ctx, control, "coordinator_task_set_priority", map[string]any{
			"task_id": task.ID, "expected_version": task.Version, "priority": priority,
		}, &result); err != nil || result.Version <= task.Version {
			t.Fatalf("failed to change fixture priority: %+v, %v", result, err)
		}
		return result.Version
	}
	selected.Version = pin(selected, 10)
	initial, err := db.ReserveDispatchBatch(grant, request, 2)
	if err != nil {
		t.Fatal(err)
	}
	// The fixture stops after storing a selection and before any native effect.
	decision, err := db.ContinueDelegatedNativeMissionWithProbe(grant, initial.NextSlot(), func(pool []string) (string, string, error) {
		if len(pool) != 1 || pool[0] != selectedWorker {
			t.Fatalf("fixture selected an unexpected writer: %v", pool)
		}
		return selectedWorker, "", nil
	})
	if err != nil || decision["task_id"] != selected.ID || decision["action"] != "DISPATCH" {
		t.Fatalf("fixture did not prepare an unlinked slot: %+v, %v", decision, err)
	}
	reason, nextTask, nextWorker := "TASK_VERSION_CHANGED", peer, peerWorker
	if workstream == "" {
		selected.Version = pin(selected, -10)
	} else {
		for version, held := range []bool{true, false} {
			var observed store.WorkstreamHold
			if err := callProductiveCoordinator(ctx, control, "coordinator_workstream_set_hold", map[string]any{
				"workstream_id": workstream, "expected_version": version, "held": held,
			}, &observed); err != nil || observed.Held != held || observed.Version != version+1 {
				t.Fatalf("workstream hold change was unconfirmed: %+v, %v", observed, err)
			}
		}
		reason, nextTask, nextWorker = "TASK_DISPATCH_POLICY_CHANGED", selected, selectedWorker
	}
	args := map[string]any{"request_id": request, "limit": 2}
	var result, replay store.MissionDispatchBatch
	const fill = "coordinator_fill_capacity"
	if err := callProductiveCoordinator(ctx, control, fill, args, &result); err != nil ||
		len(result.Results) != 2 || result.StopReason != "LIMIT_REACHED" ||
		!strings.Contains(store.Marshal(result.Results[0]), `"reason":"`+reason+`"`) {
		t.Fatalf("batch did not recover the stale slot and continue: %+v, %v", result, err)
	}
	assignment, _, queue := productiveTaskDispatch(t, result.Results[1], nextTask.ID, nextWorker)
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]any{}, &inventory); err != nil ||
		inventory.Truncated || len(inventory.Assignments) != 1 {
		t.Fatalf("native assignment resource readback was unavailable: %+v, %v", inventory, err)
	}
	current := inventory.Assignments[0]
	if _, err := time.Parse(time.RFC3339Nano, current.AssignedAt); err != nil ||
		current.AssignmentID != assignment.ID || current.CheckedAt == "" || current.NativeGoalStatus != "OBSERVED" ||
		current.NativeGoal == nil || current.NativeGoal.Status != "paused" || current.NativeGoal.TokenBudget == nil ||
		*current.NativeGoal.TokenBudget != 100 || current.NativeGoal.TokensUsed != 0 || current.NativeGoal.TimeUsedSeconds != 0 {
		t.Fatalf("resource readback did not match the exact paused worker Goal: %+v, %v", current, err)
	}
	t.Logf("assignment %s recorded at %s observed paused native Goal budget %d, tokens used %d and seconds used %d at %s",
		assignment.ID, current.AssignedAt, *current.NativeGoal.TokenBudget, current.NativeGoal.TokensUsed, current.NativeGoal.TimeUsedSeconds, current.CheckedAt)
	if err := callProductiveCoordinator(ctx, control, fill, args, &replay); err != nil || store.Marshal(result) != store.Marshal(replay) {
		t.Fatalf("batch replay changed the disposition or native receipt: %+v, %v", replay, err)
	}
	if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 ||
		snapshot.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 1 {
		t.Fatalf("recovery created unexpected delivery or ownership: %+v, %v", snapshot.NativeDelivery, err)
	}
	unassigned := selected
	if workstream != "" {
		unassigned = peer
	}
	if state, err := db.StatusForProject(unassigned.ID, grant.ProjectID); err != nil || state["state"] != core.Ready || state["version"] != unassigned.Version {
		t.Fatalf("recovery changed the unassigned task: %+v, %v", state, err)
	}
	t.Logf("capacity replay recorded %s for task %s without sending and selected assignment %s in a later slot, queue %s",
		reason, selected.ID, assignment.ID, queue)
}

func checkNativeProvisionBudget(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver) {
	t.Helper()
	const operation = "coordinator_provision_reviewer"
	const limit = 6
	if grant.MaxProvisionAttempts != limit {
		t.Fatalf("issued managed grant did not preserve the approved budget: %d", grant.MaxProvisionAttempts)
	}
	seen := make(map[string]bool, limit)
	var firstReviewer, exactWorker store.NativeWorkerReservation
	var denied store.NativeWorkerReservation
	for i := 1; i <= limit; i++ {
		args := map[string]string{"request_id": fmt.Sprintf("disposable-budget-%d", i)}
		var worker store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, control, operation, args, &worker); err != nil ||
			worker.State != store.NativeWorkerObserved || worker.NativeSessionID == "" || seen[worker.NativeSessionID] {
			t.Fatalf("attempt %d did not produce a distinct observed worker: %+v, %v", i, worker, err)
		}
		seen[worker.NativeSessionID] = true
		if i == 1 {
			firstReviewer = worker
		}
		if i == 4 {
			if err := callProductiveCoordinator(ctx, control, operation, map[string]string{"request_id": "reviewer-pool-full"}, &denied); err == nil {
				t.Fatal("full general reviewer pool accepted an additional worker")
			}
			var retired WorkerStatus
			if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{"reservation_id": firstReviewer.ID}, &retired); err != nil ||
				retired.Enrollment != core.SessionRetired {
				t.Fatalf("could not retire the first idle reviewer: %+v, %v", retired, err)
			}
		}
		if i == 5 {
			var retired WorkerStatus
			if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{"reservation_id": worker.ID}, &retired); err != nil ||
				retired.Enrollment != core.SessionRetired {
				t.Fatalf("could not retire the fifth idle reviewer: %+v, %v", retired, err)
			}
		}
		exactWorker = worker
		var view struct {
			Budget store.NativeWorkerProvisionBudget `json:"worker_provision_budget"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &view); err != nil ||
			view.Budget != (store.NativeWorkerProvisionBudget{Limit: limit, Used: i, Remaining: limit - i}) {
			t.Fatalf("attempt %d disagreed with coordinator readback: %+v, %v", i, view, err)
		}
	}
	if err := callProductiveCoordinator(ctx, control, operation, map[string]string{"request_id": "disposable-budget-exhausted"}, &denied); err == nil {
		t.Fatal("exhausted grant provisioned another reviewer")
	}
	var exact store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, operation, map[string]string{"request_id": "disposable-budget-6"}, &exact); err != nil ||
		exact.Fresh || exact.NativeSessionID != exactWorker.NativeSessionID || exact.ID != exactWorker.ID {
		t.Fatalf("exhaustion blocked exact replay: %+v, %v", exact, err)
	}
	requests, err := db.CoordinatorNativeWorkerRequests(grant)
	if err != nil || len(requests) != limit {
		t.Fatalf("unexpected reservations after exhaustion and replay: %v, %v", requests, err)
	}
	t.Logf("managed grant %d observed %d distinct provisioned native reviewers under limit %d, denied a seventh allocation and replayed the sixth",
		grant.Version, len(seen), limit)
}

func adoptIdleWorkspaceWriter(t *testing.T, ctx context.Context, control *productiveTaskObserver, writer store.NativeWorkerReservation) {
	t.Helper()
	var adopted store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_adopt_unassigned_writer", map[string]string{"reservation_id": writer.ID}, &adopted); err != nil ||
		adopted.NativeSessionID != writer.NativeSessionID {
		t.Fatalf("replacement could not adopt the verified idle writer: %+v, %v", adopted, err)
	}
}

func checkPreservedWorkspaceCleanup(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	db *store.Store, w store.Workspace, capture store.WorkspaceArtifactCapture, contents string, injector *sql.DB,
	recovery store.CoordinatorGrant, recoveryControl *productiveTaskObserver, peerWorkspace string,
) {
	t.Helper()
	priorArgs := map[string]any{"workspace_id": w.ID, "expected_version": w.Version}
	if err := callProductiveCoordinator(ctx, recoveryControl, "coordinator_workspace_cleanup", priorArgs, nil); err == nil {
		t.Fatal("archive-only grant authorized physical cleanup")
	}
	cmd := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot,
		"--mission", w.MissionID, "--expected-version", fmt.Sprint(recovery.Version), "--max-concurrency", "1", "--artifact-git", git,
		"--allow-workspace-cleanup", "--confirm")
	var issued struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	if output, err := cmd.CombinedOutput(); err != nil || json.Unmarshal(output, &issued) != nil || !issued.Grant.WorkspaceCleanupOnly() {
		t.Fatalf("could not issue the scoped cleanup grant: %q, %v", output, err)
	}
	control := connectProductiveArtifactCoordinator(t, ctx, recovery.NativeSocket, recovery.WritableCodexProfile, issued.Workspace, true)
	var availability struct {
		Cleanup      bool `json:"workspace_cleanup_delegated"`
		Mutations    bool `json:"mutations_available"`
		Dispatch     bool `json:"dispatch_delegated"`
		Verification bool `json:"artifact_verification_delegated"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &availability); err != nil ||
		!availability.Cleanup || availability.Mutations || availability.Dispatch || availability.Verification {
		t.Fatalf("cleanup-only capabilities differ from the grant: %+v, %v", availability, err)
	}
	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{"coordinator_workspace_cleanup", map[string]any{"workspace_id": w.ID, "expected_version": w.Version + 1}},
		{"coordinator_workspace_cleanup", map[string]any{"workspace_id": peerWorkspace, "expected_version": 3}},
		{"coordinator_task_admit", map[string]any{"request_id": "deny-cleanup-task", "objective": "Must remain unauthorized", "role": "implementation", "required_gate": "TEST"}},
	} {
		if err := callProductiveCoordinator(ctx, control, call.tool, call.args, nil); err == nil {
			t.Fatalf("cleanup grant allowed ineligible request %s", call.tool)
		}
	}
	preview := func(want string) {
		t.Helper()
		var result struct{ Cleanup string }
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_preview", map[string]string{"workspace_id": w.ID}, &result); err != nil || result.Cleanup != want {
			t.Fatalf("expected preview %s: %+v, %v", want, result, err)
		}
	}
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, git, append([]string{"-C", w.Repository}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("Git fixture preflight: %q, %v", output, err)
		}
	}
	gitRun("update-ref", "-d", capture.Ref, capture.Revision)
	preview("PRESERVED_ARTIFACT_UNCONFIRMED")
	gitRun("update-ref", capture.Ref, capture.Revision)
	extra := filepath.Join(w.Directory, "unpreserved-fixture.txt")
	if err := os.WriteFile(extra, []byte("valuable bytes\n"), 0600); err != nil {
		t.Fatal(err)
	}
	preview("UNPRESERVED_FILES")
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	preview("ELIGIBLE")
	checkMissingWorkspaceBlob(t, ctx, harness, git, binding, w)
	// A crash had reserved an earlier removal, but no filesystem effect
	// happened. An expired retry timer cannot turn readback into a second send.
	if _, err := injector.Exec(`UPDATE workspaces SET state='CLEANUP_PENDING',version=version+1,cleanup_attempts=1,
		retry_at='2000-01-01T00:00:00Z' WHERE id=?`, w.ID); err != nil {
		t.Fatal(err)
	}
	var held struct {
		State        string
		Attempts     int  `json:"cleanup_attempts"`
		NeedsCustody bool `json:"destructive_retry_requires_custody_confirmation"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{
		"workspace_id": w.ID, "expected_version": w.Version + 1,
	}, &held); err != nil || held.State != "CLEANUP_PENDING" || held.Attempts != 1 || !held.NeedsCustody {
		t.Fatalf("pending cleanup could not be inspected without a resend: %+v, %v", held, err)
	}
	if _, err := os.Stat(w.Directory); err != nil {
		t.Fatalf("pending cleanup authorized a second removal: %v", err)
	}
	// Return the isolated fixture to its original READY state to exercise a
	// first send with a separate finalization fault.
	if _, err := injector.Exec(`UPDATE workspaces SET state='READY',version=?,cleanup_attempts=0,retry_at='' WHERE id=?`, w.Version, w.ID); err != nil {
		t.Fatal(err)
	}
	type cleanupResult struct {
		State    string
		Version  int
		Attempts int `json:"cleanup_attempts"`
	}
	run := func(version int) cleanupResult {
		t.Helper()
		var result cleanupResult
		err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{"workspace_id": w.ID, "expected_version": version}, &result)
		if err != nil || result.State != "REMOVED" {
			t.Fatalf("physical cleanup did not converge: %+v, %v", result, err)
		}
		return result
	}
	if _, err := injector.Exec(`CREATE TRIGGER fixture_interrupt_cleanup_finish BEFORE UPDATE OF state ON workspaces
		WHEN NEW.state='REMOVED' BEGIN SELECT RAISE(ABORT,'fixture interrupts cleanup bookkeeping'); END`); err != nil {
		t.Fatal(err)
	}
	const cleanupPass = "coordinator_workspace_cleanup_pass"
	args := map[string]any{"limit": 1, "request_id": "recover-exact-removal"}
	var crashed struct {
		Workspaces []struct {
			ID    string `json:"workspace_id"`
			State string `json:"state"`
		}
	}
	if err := callProductiveCoordinator(ctx, control, cleanupPass, args, &crashed); err != nil || len(crashed.Workspaces) != 1 ||
		crashed.Workspaces[0].ID != w.ID || crashed.Workspaces[0].State != "UNCONFIRMED" {
		t.Fatalf("cleanup pass did not expose interrupted finalization: %+v, %v", crashed, err)
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_interrupt_cleanup_finish`); err != nil {
		t.Fatal(err)
	}
	pending, err := db.Workspace(w.ProjectID, w.ID)
	if err != nil || pending.State != "CLEANUP_PENDING" || pending.Attempts != 1 {
		t.Fatalf("failed finalization did not retain a cleanup reservation: %+v, %v", pending, err)
	}
	for _, path := range []string{w.Directory, filepath.Join(w.Repository, ".git", "worktrees", w.AdminID)} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("exact worktree resource remained at %s: %v", path, err)
		}
	}
	badGit := exec.CommandContext(ctx, harness, "workspace", "reconcile", "--project-root", binding.Manifest.ProjectRoot,
		"--id", w.ID, "--git", filepath.Join(w.Repository, "fixture-missing-git.exe"))
	if output, err := badGit.CombinedOutput(); err == nil {
		t.Fatalf("reconcile without a usable Git observer succeeded: %q", output)
	}
	if current, err := db.Workspace(w.ProjectID, w.ID); err != nil || current != pending {
		t.Fatalf("temporary Git error changed the pending obligation: %+v, %v", current, err)
	}
	if err := callProductiveCoordinator(ctx, recoveryControl, cleanupPass, map[string]any{"limit": 1, "request_id": "unauthorized-cleanup"}, nil); err == nil {
		t.Fatal("archive-only grant authorized a cleanup pass")
	}
	if err := callProductiveCoordinator(ctx, control, cleanupPass, map[string]any{"limit": 5, "request_id": "oversize-cleanup"}, nil); err == nil {
		t.Fatal("cleanup pass accepted a limit outside its bound")
	}
	var pass struct {
		Workspaces []struct {
			ID       string `json:"workspace_id"`
			State    string `json:"state"`
			Attempts int    `json:"cleanup_attempts"`
		}
		Truncated bool `json:"truncated"`
	}
	if err := callProductiveCoordinator(ctx, control, cleanupPass, args, &pass); err != nil ||
		pass.Truncated || len(pass.Workspaces) != 1 || pass.Workspaces[0].ID != w.ID ||
		pass.Workspaces[0].State != "REMOVED" || pass.Workspaces[0].Attempts != 1 {
		t.Fatalf("bounded pass did not record exact observed absence: %+v, %v", pass, err)
	}
	final := run(pending.Version)
	if replay := run(w.Version); final != replay || replay.Attempts != 1 {
		t.Fatalf("cleanup replay changed terminal state: %+v, %+v", final, replay)
	}
	if err := callProductiveCoordinator(ctx, control, cleanupPass, args, &pass); err != nil || len(pass.Workspaces) != 1 || pass.Workspaces[0].ID != w.ID || pass.Workspaces[0].State != "REMOVED" {
		t.Fatalf("replaying exact cleanup pass changed its target: %+v, %v", pass, err)
	}
	if err := callProductiveCoordinator(ctx, control, cleanupPass, map[string]any{"limit": 1, "request_id": "new-cleanup-pass"}, &pass); err != nil || len(pass.Workspaces) != 0 {
		t.Fatalf("settled workspace was selected again: %+v, %v", pass, err)
	}
	cmd = exec.CommandContext(ctx, git, "-C", w.Repository, "show", capture.Ref+":"+capture.Path)
	read, err := cmd.Output()
	if err != nil || string(read) != contents {
		t.Fatalf("could not recover accepted bytes from the preserved ref: %q, %v", read, err)
	}
	t.Logf("removed worktree %s and its Git registration, reconciled one interrupted cleanup, and recovered accepted bytes from %s", w.ID, capture.Revision)
}

func checkMissingWorkspaceBlob(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, w store.Workspace) {
	t.Helper()
	const auxiliary = "preserved-base-fixture.txt"
	withMissingWorktreeBlob(t, ctx, git, w, auxiliary, func() {
		cmd := exec.CommandContext(ctx, harness, "workspace", "retire", "--project-root", binding.Manifest.ProjectRoot,
			"--id", w.ID, "--git", git, "--confirm")
		if output, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(output), "workspace blob is missing") {
			t.Fatalf("cleanup did not reject missing base blob: %q, %v", output, err)
		}
	})
}

func withMissingWorktreeBlob(t *testing.T, ctx context.Context, git string, w store.Workspace, path string, check func()) {
	t.Helper()
	cmd := exec.CommandContext(ctx, git, "-C", w.Repository, "rev-parse", w.BaseRevision+":"+path)
	output, err := cmd.Output()
	oid := strings.TrimSpace(string(output))
	if err != nil || len(oid) != len(w.BaseRevision) {
		t.Fatalf("could not find the auxiliary fixture blob: %q, %v", output, err)
	}
	object := filepath.Join(w.Repository, ".git", "objects", oid[:2], oid[2:])
	saved := filepath.Join(filepath.Dir(w.Repository), "saved-fixture-blob")
	if err := os.Rename(object, saved); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Rename(saved, object); err != nil {
			t.Error(err)
		}
	}()
	check()
	if _, err := os.Stat(filepath.Join(w.Directory, path)); err != nil {
		t.Fatalf("cleanup lost the remaining copy of the auxiliary file: %v", err)
	}
}

const managedCleanupFixtureContent = "Fixture artifact that must remain recoverable after native archive and worktree cleanup.\n"

func checkRetireAcceptedManagedWriter(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, worker store.NativeWorkerReservation, workspace store.Workspace, assignment core.Assignment,
	outbox, queue string, peer store.NativeWorkerReservation, cleanup bool,
) {
	t.Helper()
	args := map[string]string{"reservation_id": worker.ID}
	var result WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_completed_managed_writer", args, &result); err == nil {
		t.Fatalf("retirement accepted an outstanding assignment and unsettled receipt: %+v", result)
	}
	if cleanup {
		var early store.WorkspaceArtifactCapture
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
			"workspace_id": workspace.ID, "task_id": assignment.TaskID, "expected_version": 1,
		}, &early); err == nil {
			t.Fatal("workspace capture accepted an outstanding assignment without a settled handoff")
		}
	}
	if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment,
		OutboxID: outbox, QueueID: queue, Receipt: "sha256:fixture-only", Payload: `{"fixture":"archive authorization"}`,
		Kind: "TEST", Outcome: "PASS", Digest: "sha256:fixture-only"}); err != nil {
		t.Fatal(err)
	}
	retained := filepath.Join(workspace.Directory, "retained-fixture.txt")
	contents := "preserve this working file\n"
	if cleanup {
		retained, contents = filepath.Join(workspace.Directory, productiveArtifactPath), managedCleanupFixtureContent
	}
	if err := os.WriteFile(retained, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	var capture store.WorkspaceArtifactCapture
	if cleanup {
		gitRun := func(args ...string) string {
			t.Helper()
			cmd := exec.CommandContext(ctx, git, append([]string{"-C", workspace.Directory, "-c", "user.name=Fixture Writer", "-c", "user.email=writer@example.invalid"}, args...)...)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("could not create the fixture writer commit: %q, %v", output, err)
			} else {
				return strings.TrimSpace(string(output))
			}
			return ""
		}
		gitRun("add", "--", productiveArtifactPath)
		gitRun("commit", "-m", "Fixture writer deliverable")
		writerRevision := gitRun("rev-parse", "HEAD")
		target, err := db.CommittedArtifactTarget(grant.ProjectID, assignment.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			Handoffs []store.CommittedArtifactHandoff `json:"artifact_handoffs"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &status); err != nil ||
			len(status.Handoffs) != 1 || status.Handoffs[0] != (store.CommittedArtifactHandoff{TaskID: assignment.TaskID, Version: target.Version, WorkspaceID: workspace.ID}) {
			t.Fatalf("coordinator could not discover the exact worktree and handoff: %+v, %v", status.Handoffs, err)
		}
		captureArgs := map[string]any{"workspace_id": workspace.ID, "task_id": assignment.TaskID, "expected_version": target.Version}
		captureArgs["expected_version"] = target.Version + 1
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", captureArgs, &capture); err == nil {
			t.Fatal("workspace capture accepted a stale handoff version")
		}
		captureArgs["expected_version"] = target.Version
		inject, err := sql.Open("sqlite", binding.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer inject.Close()
		if _, err := inject.Exec(`CREATE TRIGGER fixture_interrupt_capture BEFORE UPDATE OF state ON workspace_candidates
			WHEN NEW.state='PRESERVED' BEGIN SELECT RAISE(ABORT,'fixture interrupts capture bookkeeping'); END`); err != nil {
			t.Fatal(err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", captureArgs, &capture); err == nil {
			t.Fatal("workspace capture ignored interrupted finalization")
		}
		pending, found, err := db.WorkspaceArtifactCapture(workspace)
		if err != nil || !found || pending.State != "PENDING" || pending.Revision != writerRevision {
			t.Fatalf("capture left no durable pending reservation: %+v, %v", pending, err)
		}
		if _, err := inject.Exec("DROP TRIGGER fixture_interrupt_capture"); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("AGENT_HARNESS_MXC_CAPTURE_REPLACEMENT_PROBE") == "1" {
			checkReplacementWorkspaceCapture(t, ctx, harness, git, binding, grant, control, workspace, pending, captureArgs)
			return
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", captureArgs, &capture); err != nil ||
			capture.State != "PRESERVED" || capture.Revision != pending.Revision || capture.AssignmentID != assignment.ID {
			t.Fatalf("could not recover the exact managed artifact through MCP: %+v, %v", capture, err)
		}
		var replay store.WorkspaceArtifactCapture
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", captureArgs, &replay); err != nil || replay != capture {
			t.Fatalf("workspace capture replay changed the preserved candidate: %+v, %v", replay, err)
		}
		t.Logf("coordinator captured worktree %s assignment %s and recovered candidate %s after interrupted finalization", workspace.ID, assignment.ID, capture.Revision)
		if os.Getenv(snapshotReviewerPolicyProbe) == "capture" {
			checkCaptureSnapshotReview(t, ctx, harness, git, binding, db, grant, control, workspace, capture)
			return
		}
		cmd := exec.CommandContext(ctx, git, "-C", binding.Manifest.ProjectRoot, "update-ref", "HEAD", capture.Revision, workspace.BaseRevision)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("could not set the fixture integration target: %q, %v", output, err)
		}
		var accepted map[string]any
		if err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
			"task_id": assignment.TaskID, "expected_version": target.Version, "revision": capture.Revision,
		}, &accepted); err != nil {
			t.Fatalf("independent artifact verification failed: %v", err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", captureArgs, &replay); err != nil || replay != capture {
			t.Fatalf("accepted assignment lost exact workspace capture readback: %+v, %v", replay, err)
		}
	} else {
		evidence, err := db.SubmitEvidence(assignment, "TEST", "OBSERVED", "sha256:archive-fixture-only")
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Accept(assignment, evidence); err != nil {
			t.Fatal(err)
		}
	}
	injector, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer injector.Close()
	if _, err := injector.Exec(`CREATE TRIGGER fixture_interrupt_archive_finish BEFORE UPDATE OF finished_at ON writable_worker_retirements
		BEGIN SELECT RAISE(ABORT,'fixture interrupts archive bookkeeping'); END`); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_completed_managed_writer", args, &result); err == nil {
		t.Fatalf("archive ignored interrupted finalization: %+v", result)
	}
	if _, err := injector.Exec(`DROP TRIGGER fixture_interrupt_archive_finish`); err != nil {
		t.Fatal(err)
	}
	if _, enrollment, err := db.CoordinatorNativeWorker(grant, worker.ID); err != nil || enrollment != core.SessionEnrolled {
		t.Fatalf("failed finalization changed writer enrollment: %s, %v", enrollment, err)
	}
	peerStatus, enrollment, err := db.CoordinatorNativeWorker(grant, peer.ID)
	if err != nil || peerStatus.NativeSessionID != peer.NativeSessionID || enrollment != core.SessionEnrolled {
		t.Fatalf("archive changed independent peer enrollment: %+v, %s, %v", peerStatus, enrollment, err)
	}
	cmd := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot, "--mission", grant.MissionID,
		"--expected-version", fmt.Sprint(grant.Version), "--max-concurrency", "1", "--worker-socket", grant.NativeSocket,
		"--recover-writer-profile", grant.WritableCodexProfile, "--confirm")
	var issued struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	if output, err := cmd.Output(); err != nil || json.Unmarshal(output, &issued) != nil || !issued.Grant.WriterArchiveRecoveryOnly() {
		t.Fatalf("could not obtain a scoped archive recovery grant: %v", err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_completed_managed_writer", args, &result); err == nil {
		t.Fatal("displaced grant could still settle the archive")
	}
	fresh := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, issued.Workspace, true)
	var view struct {
		Retirement store.NativeWorkerReservation `json:"recoverable_writer_retirement"`
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_context", map[string]string{}, &view); err != nil || view.Retirement.ID != worker.ID {
		t.Fatalf("replacement grant did not discover the pending managed archive: %+v, %v", view, err)
	}
	var denied WorkerStatus
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_retire_completed_managed_writer", map[string]any{
		"reservation_id": worker.ID, "cleanup_workspace": true,
	}, &denied); err == nil {
		t.Fatal("archive-only recovery grant authorized combined cleanup")
	}
	if finished, err := db.CompletedWritableRetirement(grant.ProjectID, worker.ID); err != nil || finished {
		t.Fatalf("denied combined operation changed archive state: %t, %v", finished, err)
	}
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_retire_completed_managed_writer", args, &result); err != nil ||
		result.Execution != "OBSERVED_ARCHIVED" || result.Enrollment != core.SessionRetired || result.Observation == nil || result.Observation.Turn == nil ||
		result.Observation.Turn.Status != "interrupted" {
		t.Fatalf("accepted writer was not observed archived: %s, %v", store.Marshal(result), err)
	}
	var replay WorkerStatus
	if err := callProductiveCoordinator(ctx, fresh, "coordinator_retire_completed_managed_writer", args, &replay); err != nil || replay.Execution != "ARCHIVE_RECORDED" {
		t.Fatalf("native archive replay did not retain outcome: %+v, %v", replay, err)
	}
	if obligation, err := db.WorkspaceCleanupObligation(workspace); err != nil || obligation != "RETAINED_USED_WRITER_WORKSPACE" {
		t.Fatalf("archived writer released a filesystem obligation: %s, %v", obligation, err)
	}
	if read, err := os.ReadFile(retained); err != nil || string(read) != contents {
		t.Fatalf("archive changed workspace bytes: %q, %v", read, err)
	}
	t.Logf("recovery-only grant confirmed the native archive of managed writer %s after interrupted bookkeeping, retained workspace %s and peer enrollment", worker.NativeSessionID, workspace.ID)
	if cleanup {
		checkPreservedWorkspaceCleanup(t, ctx, harness, git, binding, db, workspace, capture, contents, injector, issued.Grant, fresh, peer.WorkspaceID)
	}
}

func checkReplacementWorkspaceCapture(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, workspace store.Workspace, pending store.WorkspaceArtifactCapture, args map[string]any) {
	t.Helper()
	cmd := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", binding.Manifest.ProjectRoot,
		"--mission", grant.MissionID, "--expected-version", fmt.Sprint(grant.Version), "--max-concurrency", "2", "--dispatch-codex", grant.CodexExecutable,
		"--worker-socket", grant.NativeSocket, "--writable-worker-profile", grant.WritableCodexProfile, "--workspace-writers", "--artifact-git", git,
		"--allow-workspace-capture", "--confirm")
	var issued struct {
		Grant     store.CoordinatorGrant
		Workspace string `json:"coordinator_workspace"`
	}
	if output, err := cmd.CombinedOutput(); err != nil || json.Unmarshal(output, &issued) != nil || !issued.Grant.AllowWorkspaceCapture {
		t.Fatalf("could not issue replacement capture grant: %q, %v", output, err)
	}
	var replay store.WorkspaceArtifactCapture
	const tool = "coordinator_workspace_capture_artifact"
	if err := callProductiveCoordinator(ctx, control, tool, args, &replay); err == nil {
		t.Fatal("displaced grant recovered a published workspace ref")
	}
	replacement := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, issued.Workspace, true)
	cmd = exec.CommandContext(ctx, git, "-C", workspace.Repository, "update-ref", "-d", pending.Ref, pending.Revision)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("could not exercise unpublished-ref fencing: %q, %v", output, err)
	}
	if err := callProductiveCoordinator(ctx, replacement, tool, args, &replay); err == nil {
		t.Fatal("replacement grant could publish a missing ref for the original writer")
	}
	cmd = exec.CommandContext(ctx, git, "-C", workspace.Repository, "update-ref", pending.Ref, pending.Revision)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("could not restore the exact observed fixture ref: %q, %v", output, err)
	}
	if err := callProductiveCoordinator(ctx, replacement, tool, args, &replay); err != nil || replay.State != "PRESERVED" ||
		replay.Revision != pending.Revision || replay.AssignmentID != pending.AssignmentID {
		t.Fatalf("replacement did not recover the exact prior ref: %+v, %v", replay, err)
	}
	t.Logf("replacement grant %d recovered candidate %s for assignment %s only after its existing ref was restored", issued.Grant.Version, replay.Revision, replay.AssignmentID)
}

func probeManagedWriterRetirementReadback(t *testing.T, ctx context.Context, grant store.CoordinatorGrant, interrupted, peer string, queues []string) {
	t.Helper()
	observer, err := connectProductiveTaskObserverWithCapabilities(ctx, grant.NativeSocket, grant.WritableCodexProfile, true, true)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.conn.CloseNow()
	for i, thread := range []string{interrupted, peer} {
		var queue struct {
			Data       []struct{ ID string }
			NextCursor *string
		}
		params := map[string]any{"threadId": thread, "limit": 2}
		if err := observer.call(ctx, "thread/queue/list", params, &queue); err != nil || queue.Data == nil || len(queue.Data) > 1 || queue.NextCursor != nil {
			t.Fatalf("could not read the bounded native queue for %s: %v", thread, err)
		}
		if len(queue.Data) == 1 && queue.Data[0].ID != queues[i] {
			t.Fatalf("queue item differed from the exact Harness receipt for %s", thread)
		}
		var terminals struct {
			Data       []json.RawMessage
			NextCursor *string
		}
		err := observer.call(ctx, "thread/backgroundTerminals/list", params, &terminals)
		if err != nil || terminals.Data == nil || len(terminals.Data) != 0 || terminals.NextCursor != nil {
			t.Fatalf("could not prove an empty background terminal inventory for %s: %v", thread, err)
		}
		t.Logf("retirement readback for %s found %d queued directives and zero reported background terminals", thread, len(queue.Data))
	}
	// Verify the endpoint can see an item it explicitly queues. This does
	// not initiate a native turn and the exact disposable item is deleted.
	var added struct{ QueuedSubmission struct{ ID string } }
	if err := observer.call(ctx, "thread/queue/add", map[string]any{
		"threadId": interrupted, "clientUserMessageId": core.NewID(),
		"input": []map[string]string{{"type": "text", "text": "Inert queue inventory fixture"}},
	}, &added); err != nil || added.QueuedSubmission.ID == "" {
		t.Fatalf("inert native queue positive control could not be added: %v", err)
	}
	var pending struct {
		Data       []struct{ ID string }
		NextCursor *string
	}
	if err := observer.call(ctx, "thread/queue/list", map[string]any{"threadId": interrupted, "limit": 2}, &pending); err != nil ||
		len(pending.Data) != 1 || pending.Data[0].ID != added.QueuedSubmission.ID || pending.NextCursor != nil {
		t.Fatalf("native queue did not report the inert positive control: %v", err)
	}
	var deleted struct{ Deleted bool }
	if err := observer.call(ctx, "thread/queue/delete", map[string]string{"threadId": interrupted, "queuedSubmissionId": added.QueuedSubmission.ID}, &deleted); err != nil || !deleted.Deleted {
		t.Fatalf("inert positive queue control was not removed: %v", err)
	}
	var after struct {
		Data       []json.RawMessage
		NextCursor *string
	}
	if err := observer.call(ctx, "thread/queue/list", map[string]any{"threadId": interrupted, "limit": 1}, &after); err != nil ||
		after.Data == nil || len(after.Data) != 0 || after.NextCursor != nil {
		t.Fatalf("native queue did not confirm the removed positive control: %v", err)
	}
	t.Log("experimental queue list observed and cleared an App Server queue fixture; its earlier empty results did not resolve Harness CLI queue receipts")
}
