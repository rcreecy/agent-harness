package activation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"agent-harness/internal/core"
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
	parent := filepath.Join(filepath.Dir(binding.Manifest.ProjectRoot), "wt")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	type lane struct {
		workspace store.Workspace
		task      core.Task
		writer    store.NativeWorkerReservation
	}
	lanes := make([]lane, 2)
	for i := range lanes {
		_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Inert workspace route fixture", "TEST", core.RoleImplementation, nil)
		if err != nil {
			t.Fatal(err)
		}
		current := &lanes[i]
		current.task = task
		request := fmt.Sprintf("worktree-lane-%d", i)
		cmd := exec.CommandContext(ctx, harness, "workspace", "prepare", "--project-root", binding.Manifest.ProjectRoot,
			"--workspace-root", parent, "--mission", grant.MissionID, "--base", base, "--git", git, "--request-id", request, "--confirm")
		out, err := cmd.CombinedOutput()
		if err != nil || json.Unmarshal(out, &current.workspace) != nil || current.workspace.State != "READY" {
			t.Fatalf("worktree fixture could not be prepared: %q, %v", out, err)
		}
		args := map[string]any{"request_id": request, "workspace_id": current.workspace.ID, "task_id": task.ID, "expected_version": task.Version}
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", args, &current.writer); err != nil ||
			current.writer.State != "OBSERVED" || current.writer.WorkspaceID != current.workspace.ID || current.writer.NativeSessionID == "" {
			t.Fatalf("installed MCP did not observe workspace writer: %+v, %v", current.writer, err)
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
	var queues []string
	seen := map[string]bool{}
	for i, current := range lanes {
		var result map[string]any
		if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": fmt.Sprintf("worktree-dispatch-%d", i)}, &result); err != nil {
			t.Fatal(err)
		}
		_, _, queue := productiveTaskDispatch(t, result, current.task.ID, current.writer.NativeSessionID)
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
}
