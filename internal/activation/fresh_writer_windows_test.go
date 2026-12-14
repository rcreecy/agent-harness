//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"fmt"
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
		SettledTurn string `json:"settled_turn_id"`
	}
	var outcome launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &outcome); err != nil ||
		outcome.Reservation.State != store.NativeWorkerObserved ||
		(outcome.Delivery["state"] != "SUBMITTED_UNKNOWN" && outcome.Delivery["state"] != "DELIVERED") ||
		outcome.Delivery["queued_message_id"] == "" || outcome.Generation != 1 {
		t.Fatalf("fresh launch did not bind a native thread and queue: %+v, %v", outcome, err)
	}
	worker := outcome.Reservation.NativeSessionID
	observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, workspace.Directory, worker)
	if err != nil || observed.State != nativecontrol.Observed || observed.Goal != nil {
		t.Fatalf("fresh thread and absent Goal not confirmed: %+v, %v", observed, err)
	}
	assignment := core.Assignment{ID: outcome.Delivery["assignment_id"], TaskID: stage.TaskID, SessionID: worker, Generation: outcome.Generation}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outcome.Delivery["outbox_id"])
	context, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || context.AgentDefinition == nil || *context.AgentDefinition != profile ||
		context.Execution == nil || context.Execution.WorkflowVersion != workflow.Version {
		t.Fatalf("fresh execution lost its pinned context: %+v, %v", receipt, err)
	}
	var replay launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &replay); err != nil ||
		replay.Reservation.ID != outcome.Reservation.ID || replay.Reservation.NativeSessionID != worker ||
		replay.Digest != outcome.Digest || replay.Delivery["queued_message_id"] != outcome.Delivery["queued_message_id"] {
		t.Fatalf("fresh replay changed the durable execution: %+v, %v", replay, err)
	}
	t.Logf("fresh thread %s, queue %s, outbox %s, pinned context %s, no Goal.", worker,
		outcome.Delivery["queued_message_id"], outcome.Delivery["outbox_id"], outcome.Digest)
	if anonymous {
		t.Log("Anonymous runtime evidence covers allocation and queue submission.")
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
