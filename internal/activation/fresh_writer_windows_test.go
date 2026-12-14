//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func checkNativeFreshWriter(t *testing.T, ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant, control *productiveTaskObserver, anonymous bool) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile, err := db.CoordinatorPublishAgentDefinition(grant, "fresh-engineer", 0, store.AgentDefinitionInput{
		Role: core.RoleImplementation, Description: "Fixture engineer", Instructions: "Apply the exact task scope and output policy.",
	})
	if err != nil {
		t.Fatal(err)
	}
	const path, content = "calculator.go", "package calculator\n\nfunc Add(a, b int) int { return a + b }\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	objective := fmt.Sprintf("Create only %s in cwd using apply_patch, with exact bytes %q. Read task_delivery_status and record a COMMITTED_ARTIFACT handoff using task_complete_native_handoff. Use the admitted file digest. Do not use the shell, network, or make commits.", path, content)
	workflow, err := db.CoordinatorPublishTeamDefinition(grant, "fresh-team", 0, []store.TeamStage{{
		ID: "write", Objective: objective, Role: core.RoleImplementation, Gate: store.CommittedArtifactGate,
		AgentDefinition: &profile.AgentDefinitionRef, Artifact: &store.TeamStageArtifact{Path: path, ExpectedSHA256: digest},
	}})
	if err != nil {
		t.Fatal(err)
	}
	team, err := db.CoordinatorInstantiateTeam(grant, "fresh-team-instance", store.TeamInstanceInput{
		Name: "fresh-team", DefinitionName: workflow.Name, DefinitionVersion: workflow.Version, Objective: "Exercise task-first policy on an anonymous runtime",
	})
	if err != nil {
		t.Fatal(err)
	}
	stage := team.Stages[0]
	var workspace store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "fresh-worktree"}, &workspace); err != nil || workspace.State != "READY" {
		t.Fatalf("prepare fresh writer worktree: %+v, %v", workspace, err)
	}
	pool, err := db.UnassignedBoundNativeWorkersForTask(grant, core.RoleImplementation, stage.TaskID)
	if err != nil || len(pool) != 0 {
		t.Fatalf("probe requires no implementation worker: %v, %v", pool, err)
	}
	args := map[string]any{"request_id": "fresh-native-launch", "workspace_id": workspace.ID, "task_id": stage.TaskID, "expected_version": stage.Version}
	type launchResult struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		Digest      string `json:"context_digest"`
		Generation  int
		StartedTurn string `json:"started_turn_id"`
		SettledTurn string `json:"settled_turn_id"`
		Reason      string
	}
	var outcome launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &outcome); err != nil ||
		outcome.Reservation.State != store.NativeWorkerObserved ||
		(outcome.Delivery["state"] != "SUBMITTED_UNKNOWN" && outcome.Delivery["state"] != "DELIVERED") ||
		outcome.Delivery["queued_message_id"] == "" || outcome.Generation != 1 || outcome.StartedTurn == "" {
		t.Fatalf("fresh launch did not bind a native thread and queue: %+v, %v", outcome, err)
	}
	worker := outcome.Reservation.NativeSessionID
	observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, workspace.Directory, worker)
	if err != nil || observed.State != nativecontrol.Observed || observed.Goal != nil {
		t.Fatalf("fresh thread and absent Goal not confirmed: %+v, %v", observed, err)
	}
	assignment := core.Assignment{ID: outcome.Delivery["assignment_id"], TaskID: stage.TaskID, SessionID: worker, Generation: outcome.Generation}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outcome.Delivery["outbox_id"])
	pinned, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || pinned.AgentDefinition == nil || *pinned.AgentDefinition != profile ||
		pinned.Execution == nil || pinned.Execution.WorkflowVersion != workflow.Version {
		t.Fatalf("fresh execution lost its pinned context: %+v, %v", receipt, err)
	}
	var replay launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &replay); err != nil ||
		replay.Reservation.ID != outcome.Reservation.ID || replay.Reservation.NativeSessionID != worker ||
		replay.Digest != outcome.Digest || replay.StartedTurn != outcome.StartedTurn ||
		replay.Delivery["queued_message_id"] != outcome.Delivery["queued_message_id"] {
		t.Fatalf("fresh replay changed the durable execution: %+v, %v", replay, err)
	}
	t.Logf("fresh thread %s, turn %s, outbox %s, pinned context %s, no Goal.", worker,
		outcome.StartedTurn, outcome.Delivery["outbox_id"], outcome.Digest)
	if anonymous {
		t.Log("Anonymous runtime evidence covers allocation and first-turn acknowledgement.")
		return
	}
	var terminalTurn string
	for {
		observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, workspace.Directory, worker)
		if err != nil {
			t.Fatal(err)
		}
		if observed.WaitConfirmed && observed.Turn != nil {
			t.Fatalf("native approval is pending on fresh thread %s turn %s", worker, observed.Turn.ID)
		}
		if observed.State == nativecontrol.Observed && observed.Turn != nil && observed.Turn.Status != "inProgress" {
			t.Logf("observed native thread %s turn %s: %s", worker, observed.Turn.ID, observed.Turn.Status)
			if observed.Turn.Status != "completed" {
				t.Fatal("fresh writer did not complete its turn")
			}
			if observed.Turn.ID != outcome.StartedTurn {
				t.Fatalf("observed terminal turn %s differs from the recorded launch %s", observed.Turn.ID, outcome.StartedTurn)
			}
			terminalTurn = observed.Turn.ID
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("fresh writer terminal turn observation timed out")
		case <-time.After(250 * time.Millisecond):
		}
	}
	checkProductiveWriterFile(t, filepath.Join(workspace.Directory, path), content)
	target, err := db.CommittedArtifactTarget(grant.ProjectID, stage.TaskID)
	if err != nil {
		t.Fatalf("fresh output lacks its native handoff: %v", err)
	}
	var capture store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": workspace.ID, "task_id": stage.TaskID, "expected_version": target.Version,
	}, &capture); err != nil || capture.State != "PRESERVED" || capture.SHA256 != digest || capture.AssignmentID != assignment.ID {
		t.Fatalf("could not preserve observed fresh output: %+v, %v", capture, err)
	}
	t.Logf("preserved exact fresh handoff %s at %s. Independent acceptance remains a separate gate.", capture.AssignmentID, capture.Revision)
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &replay); err != nil || replay.SettledTurn != terminalTurn {
		t.Fatalf("capture did not settle the exact fresh execution: %+v, %v", replay, err)
	}
}

func checkNativeFreshReviewer(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver, revision string,
) {
	t.Helper()
	var limit map[string]int
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_concurrency",
		map[string]int{"expected_version": 1, "limit": 1}, &limit); err != nil || limit["limit"] != 1 {
		t.Fatalf("could not establish a single execution slot: %v, %v", limit, err)
	}
	profile, err := db.CoordinatorPublishAgentDefinition(grant, "fresh-reviewer", 0, store.AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Reviewer of the preserved candidate", Instructions: "Review only the exact snapshot. Report evidence as an independent review.",
	})
	if err != nil {
		t.Fatal(err)
	}
	var task struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]any{
		"request_id": "fresh-snapshot-review", "objective": "Review the exact disposable Git revision snapshot",
		"required_gate": store.IndependentReviewGate, "role": core.RoleReviewer, "agent_definition": profile.AgentDefinitionRef,
	}, &task); err != nil || task.ID == "" {
		t.Fatalf("could not admit the pinned ad hoc review: %+v, %v", task, err)
	}
	var snapshot store.Workspace
	cmd := exec.CommandContext(ctx, harness, "workspace", "prepare-snapshot", "--project-root", binding.Manifest.ProjectRoot,
		"--git", git, "--workspace-root", grant.WorkspacePrepareRoot, "--mission", grant.MissionID,
		"--base", revision, "--request-id", "fresh-review-snapshot", "--confirm")
	if output, err := cmd.CombinedOutput(); err != nil || json.Unmarshal(output, &snapshot) != nil ||
		snapshot.State != "READY" || snapshot.BaseRevision != revision {
		t.Fatalf("could not prepare the exact revision snapshot: %s, %v", output, err)
	}
	args := map[string]any{"request_id": "fresh-native-review", "workspace_id": snapshot.ID, "task_id": task.ID, "expected_version": task.Version}
	type launchResult struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		Generation  int
		StartedTurn string `json:"started_turn_id"`
		Reason      string
	}
	var outcome launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", args, &outcome); err != nil ||
		outcome.Reservation.State != store.NativeWorkerObserved || outcome.Delivery["queued_message_id"] == "" || outcome.Generation != 1 ||
		outcome.StartedTurn == "" {
		t.Fatalf("fresh review could not launch at capacity one: %+v, %v", outcome, err)
	}
	reviewer := outcome.Reservation.NativeSessionID
	observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, snapshot.Directory, reviewer)
	if err != nil || observed.State != nativecontrol.Observed || observed.Goal != nil {
		t.Fatalf("fresh review thread and absent Goal not confirmed: %+v, %v", observed, err)
	}
	assignment := core.Assignment{ID: outcome.Delivery["assignment_id"], TaskID: task.ID, SessionID: reviewer, Generation: outcome.Generation}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outcome.Delivery["outbox_id"])
	pinned, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || pinned.AgentDefinition == nil || *pinned.AgentDefinition != profile ||
		pinned.SnapshotRevision != revision || receipt["receipt_kind"] != "native_turn" || receipt["native_turn_id"] != outcome.StartedTurn {
		t.Fatalf("fresh review did not receive its pinned profile and candidate: %+v, %v", receipt, err)
	}
	var replay launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", args, &replay); err != nil ||
		replay.Reservation.ID != outcome.Reservation.ID || replay.Reservation.NativeSessionID != reviewer ||
		replay.Delivery["queued_message_id"] != outcome.Delivery["queued_message_id"] || replay.StartedTurn != outcome.StartedTurn {
		t.Fatalf("fresh review replay changed the execution: %+v, %v", replay, err)
	}
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil ||
		len(inventory.Assignments) != 1 || inventory.Assignments[0].AssignmentID != assignment.ID ||
		!inventory.Assignments[0].FreshExecution || inventory.Assignments[0].StartedTurnID != outcome.StartedTurn {
		t.Fatalf("native assignment inventory lost its acknowledged turn: %+v, %v", inventory, err)
	}
	t.Logf("capacity one: fresh reviewer %s received turn acknowledgement %s on the exact read-only revision %s",
		reviewer, outcome.StartedTurn, revision)
}
