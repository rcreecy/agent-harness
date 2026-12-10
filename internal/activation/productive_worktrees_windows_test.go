package activation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

// Run two exact fixture edits through Harness. Native approval requests are
// observed only. Both active turns can remain pending at the approval boundary.
func checkProductiveWorktreeWriters(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, base string,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := binding.Manifest.ProjectRoot
	pool := filepath.Join(filepath.Dir(root), "wt")
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	type lane struct {
		file, contents, digest string
		task                   core.Task
		workspace              store.Workspace
		writer                 store.NativeWorkerReservation
		observer               *productiveTaskObserver
	}
	lanes := []lane{
		{file: "lane-one.txt", contents: "Isolated native lane one\n"},
		{file: "lane-two.txt", contents: "Isolated native lane two\n"},
	}
	for i := range lanes {
		l := &lanes[i]
		l.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(l.contents)))
		objective := fmt.Sprintf("Use apply_patch first to create %s in your cwd with the exact contents %q. Then call agent_harness.task_delivery_status and task_complete_native_handoff using the returned queued_message_id. Use request_id lab-handoff, payload lab-handoff, kind TEST, outcome PASS, and sha256:%s as both receipt_digest and digest. Only edit the assigned file. No shell or networking.", l.file, l.contents, l.digest)
		_, l.task, err = db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, objective, core.RoleImplementation, l.file, l.digest, nil)
		if err != nil {
			t.Fatal(err)
		}
		request := "native-" + l.file
		cmd := exec.CommandContext(ctx, harness, "workspace", "prepare", "--project-root", root, "--workspace-root", pool, "--mission", grant.MissionID,
			"--base", base, "--git", git, "--request-id", request, "--confirm")
		out, err := cmd.CombinedOutput()
		if err != nil || json.Unmarshal(out, &l.workspace) != nil || l.workspace.State != "READY" {
			t.Fatalf("worktree preparation failed: %s, %v", out, err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{
			"request_id": request, "workspace_id": l.workspace.ID, "task_id": l.task.ID, "expected_version": l.task.Version,
		}, &l.writer); err != nil || l.writer.State != store.NativeWorkerObserved || l.writer.WorkspaceID != l.workspace.ID {
			t.Fatalf("native writer provisioning failed: %+v, %v", l.writer, err)
		}
		l.observer, err = connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.observer.conn.CloseNow() })
		l.observer.threadID = l.writer.NativeSessionID
		l.observer.writerArtifact = filepath.Join(l.workspace.Directory, l.file)
		if err := l.observer.attach(ctx, l.workspace.Directory); err != nil {
			t.Fatal(err)
		}
		if checked, err := nativecontrol.CheckManagedWorkspaceWriter(ctx, grant.NativeSocket, l.workspace.Directory, grant.WritableCodexProfile,
			l.writer.NativeSessionID); err != nil || checked.State != nativecontrol.Observed {
			t.Fatalf("worker policy check failed: %+v, %v", checked, err)
		}
		if _, err := os.Lstat(l.observer.writerArtifact); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("assigned artifact already exists: %s", l.file)
		}
	}
	if lanes[0].writer.NativeSessionID == lanes[1].writer.NativeSessionID || samePath(lanes[0].workspace.Directory, lanes[1].workspace.Directory) {
		t.Fatal("both lanes acquired the same native session or workspace")
	}
	args := map[string]any{"request_id": "productive-worktree-capacity", "limit": len(lanes)}
	var batch store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &batch); err != nil || len(batch.Results) != len(lanes) {
		t.Fatalf("did not submit two worktree assignments: %+v, %v", batch, err)
	}
	var replay store.MissionDispatchBatch
	if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &replay); err != nil || store.Marshal(replay) != store.Marshal(batch) {
		t.Fatalf("capacity replay changed queue acknowledgement: %+v, %v", replay, err)
	}
	seen := make(map[string]bool)
	for i, l := range lanes {
		a, outbox, queue := productiveTaskDispatch(t, batch.Results[i], l.task.ID, l.writer.NativeSessionID)
		if seen[queue] {
			t.Fatal("both distinct assignments received the same queue ID")
		}
		seen[queue] = true
		for l.observer.completed.ID == "" {
			if _, err := l.observer.receive(ctx); err != nil {
				if !errors.Is(err, errProductiveNativeApproval) && !errors.Is(err, errProductiveNativeApprovalWait) {
					t.Fatal(err)
				}
				break
			}
		}
		if l.observer.started.ID == "" || l.observer.fileChanges != 1 {
			t.Fatalf("writer failed to produce its exact file during the observed turn: %s", l.writer.NativeSessionID)
		}
		checkProductiveWriterFile(t, l.observer.writerArtifact, l.contents)
		a.Generation = 1
		if state, err := db.AssignmentTaskState(grant.ProjectID, a); err != nil || (state != core.Assigned && state != core.Verifying) {
			t.Fatalf("writer did not retain its exact assignment: %s, %v", state, err)
		}
		if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, a, outbox); err != nil || receipt["queued_message_id"] != queue {
			t.Fatalf("queue receipt did not match the recorded writer assignment: %+v, %v", receipt, err)
		}
		t.Logf("worktree %s writer %s turn %s assignment %s queue %s", l.workspace.ID, l.writer.NativeSessionID, l.observer.started.ID, a.ID, queue)
	}
	for i, l := range lanes {
		for _, forbidden := range []string{filepath.Join(root, l.file), filepath.Join(lanes[1-i].workspace.Directory, l.file)} {
			if _, err := os.Lstat(forbidden); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("worker artifact crossed a checkout boundary: %s", forbidden)
			}
		}
		var worker WorkerStatus
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": l.writer.ID}, &worker); err != nil ||
			worker.Execution != "WAITING_ON_APPROVAL" || worker.Observation == nil || worker.Observation.Turn == nil ||
			worker.Observation.Turn.ID != l.observer.started.ID || worker.Observation.Turn.Status != "inProgress" {
			t.Fatalf("did not independently observe both exact turns waiting for approval: %+v, %v", worker, err)
		}
		t.Logf("coordinator independently observed %s for turn %s", worker.Execution, worker.Observation.Turn.ID)
	}
	t.Log("two live native writer turns each produced their separately assigned file. Both then waited for native approval. The trial sent no approval response.")
	// Use the end of the reported start second to avoid overstating overlap
	// when the filesystem clock has finer resolution than the turn clock.
	latestStart := time.Time{}
	for _, l := range lanes {
		if l.observer.started.StartedAt == nil || *l.observer.started.StartedAt <= 0 {
			t.Log("native turn-start timestamp unavailable; overlap established for live turns only")
			return
		}
		if bound := time.Unix(*l.observer.started.StartedAt+1, 0); bound.After(latestStart) {
			latestStart = bound
		}
	}
	for _, l := range lanes {
		info, err := os.Stat(l.observer.writerArtifact)
		if err != nil {
			t.Fatal(err)
		}
		if info.ModTime().Before(latestStart) {
			t.Log("timestamps did not establish both writes following both turn starts; overlap established for live turns only")
			return
		}
		t.Logf("%s last write %s after latest bounded native turn start %s", l.file, info.ModTime().UTC().Format(time.RFC3339Nano), latestStart.UTC().Format(time.RFC3339Nano))
	}
}
