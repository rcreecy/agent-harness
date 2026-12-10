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
	repairTrial := os.Getenv(productiveTaskWriter) == "worktree-repair"
	interruptTrial := os.Getenv(productiveTaskWriter) == "worktree-interrupt"
	blockerTrial := repairTrial || interruptTrial || os.Getenv(productiveTaskWriter) == "worktree-blocker"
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
		workstream             string
		assignment             core.Assignment
		outbox, queue          string
	}
	lanes := []lane{
		{file: "lane-one.txt", contents: "Isolated native lane one\n"},
		{file: "lane-two.txt", contents: "Isolated native lane two\n"},
	}
	if repairTrial {
		lanes = lanes[:1]
	}
	for i := range lanes {
		l := &lanes[i]
		l.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(l.contents)))
		objective := fmt.Sprintf("Use apply_patch first to create %s in your cwd with the exact contents %q. Then call agent_harness.task_delivery_status and task_complete_native_handoff using the returned queued_message_id. Use request_id lab-handoff, payload lab-handoff, kind TEST, outcome PASS, and sha256:%s as both receipt_digest and digest. Only edit the assigned file. No shell or networking.", l.file, l.contents, l.digest)
		request := "native-" + l.file
		if blockerTrial {
			var workstream store.Workstream
			if err := callProductiveCoordinator(ctx, control, "coordinator_workstream_create", map[string]string{
				"request_id": request, "name": l.file, "objective": "Verify independent native work while a peer awaits approval",
			}, &workstream); err != nil || workstream.ID == "" {
				t.Fatalf("could not create independent workstream: %+v, %v", workstream, err)
			}
			l.workstream = workstream.ID
			var admitted struct {
				ID      string `json:"task_id"`
				Version int    `json:"admitted_version"`
			}
			if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]string{
				"request_id": request, "objective": objective, "required_gate": "TEST", "role": core.RoleImplementation, "workstream_id": workstream.ID,
			}, &admitted); err != nil || admitted.ID == "" || admitted.Version < 1 {
				t.Fatalf("could not admit independent workstream task: %+v, %v", admitted, err)
			}
			l.task = core.Task{ID: admitted.ID, Version: admitted.Version}
		} else {
			_, l.task, err = db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, objective, core.RoleImplementation, l.file, l.digest, nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		prepare := []string{"workspace", "prepare", "--project-root", root, "--workspace-root", pool, "--mission", grant.MissionID,
			"--base", base, "--git", git, "--request-id", request, "--confirm"}
		if l.workstream != "" {
			prepare = append(prepare, "--workstream", l.workstream)
		}
		cmd := exec.CommandContext(ctx, harness, prepare...)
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
	if len(lanes) == 2 && (lanes[0].writer.NativeSessionID == lanes[1].writer.NativeSessionID || samePath(lanes[0].workspace.Directory, lanes[1].workspace.Directory)) {
		t.Fatal("both lanes acquired the same native session or workspace")
	}
	fill := func(request string, limit int) []map[string]any {
		t.Helper()
		args := map[string]any{"request_id": request, "limit": limit}
		var batch, replay store.MissionDispatchBatch
		if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &batch); err != nil || len(batch.Results) != limit {
			t.Fatalf("capacity fill did not submit %d assignments: %+v, %v", limit, batch, err)
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_fill_capacity", args, &replay); err != nil || store.Marshal(replay) != store.Marshal(batch) {
			t.Fatalf("capacity replay changed queue acknowledgement: %+v, %v", replay, err)
		}
		return batch.Results
	}
	confirmWait := func(l lane) {
		t.Helper()
		var worker WorkerStatus
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": l.writer.ID}, &worker); err != nil ||
			worker.Execution != "WAITING_ON_APPROVAL" || worker.Observation == nil || worker.Observation.Turn == nil ||
			worker.Observation.Turn.ID != l.observer.started.ID || worker.Observation.Turn.Status != "inProgress" {
			t.Fatalf("did not independently observe exact turn waiting for approval: %+v, %v", worker, err)
		}
		t.Logf("coordinator independently observed %s for turn %s", worker.Execution, worker.Observation.Turn.ID)
	}
	var results []map[string]any
	if !blockerTrial {
		results = fill("productive-worktree-capacity", len(lanes))
	}
	const stopRequest = "stop-one-worktree-writer"
	stopWriter := func(l lane, replay bool) {
		t.Helper()
		var stopped store.NativeInterruptAttempt
		if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", map[string]string{
			"reservation_id": l.writer.ID, "turn_id": l.observer.started.ID, "request_id": stopRequest,
		}, &stopped); err != nil || stopped.State != "OBSERVED" || stopped.Replayed != replay ||
			stopped.Observation == nil || stopped.Observation.TurnStatus != "interrupted" || stopped.TurnID != l.observer.started.ID {
			t.Fatalf("native interruption was not confirmed: %+v, %v", stopped, err)
		}
	}
	seen := make(map[string]bool)
	for i := range lanes {
		l := &lanes[i]
		if blockerTrial {
			if i == 1 {
				confirmWait(lanes[0])
				if interruptTrial {
					stopWriter(lanes[0], false)
					t.Logf("coordinator stopped exact turn %s before filling the peer workstream %s", lanes[0].observer.started.ID, l.workstream)
				} else {
					t.Logf("dispatching workstream %s only after workstream %s reached native approval", l.workstream, lanes[0].workstream)
				}
			}
			results = append(results, fill("productive-worktree-"+l.file, 1)...)
		}
		a, outbox, queue := productiveTaskDispatch(t, results[i], l.task.ID, l.writer.NativeSessionID)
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
		l.assignment, l.outbox, l.queue = a, outbox, queue
		if state, err := db.AssignmentTaskState(grant.ProjectID, a); err != nil || state != core.Assigned {
			t.Fatalf("writer did not retain its exact assignment: %s, %v", state, err)
		}
		if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, a, outbox); err != nil || receipt["queued_message_id"] != queue || receipt["state"] != "SUBMITTED_UNKNOWN" {
			t.Fatalf("queue receipt did not match the recorded writer assignment: %+v, %v", receipt, err)
		}
		t.Logf("worktree %s writer %s turn %s assignment %s queue %s", l.workspace.ID, l.writer.NativeSessionID, l.observer.started.ID, a.ID, queue)
	}
	if repairTrial {
		first := lanes[0]
		confirmWait(first)
		stopWriter(first, false)
		checkProductiveManagedRepair(t, ctx, harness, git, binding, grant, control, db, first.workspace, first.observer,
			first.assignment, first.outbox, first.contents, func() map[string]any { return fill("repaired-writer-capacity", 1)[0] })
		return
	}
	for i, l := range lanes {
		for _, forbidden := range []string{filepath.Join(root, l.file), filepath.Join(lanes[1-i].workspace.Directory, l.file)} {
			if _, err := os.Lstat(forbidden); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("worker artifact crossed a checkout boundary: %s", forbidden)
			}
		}
		if interruptTrial && i == 0 {
			stopWriter(l, true)
			observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, l.workspace.Directory, l.writer.NativeSessionID)
			if err != nil || observed.Turn == nil || observed.Turn.ID != l.observer.started.ID || observed.Turn.Status != "interrupted" {
				t.Fatalf("native readback did not confirm the stopped writer: %+v, %v", observed, err)
			}
			checkProductiveWriterFile(t, l.observer.writerArtifact, l.contents)
			if state, err := db.AssignmentTaskState(grant.ProjectID, l.assignment); err != nil || state != core.Assigned {
				t.Fatalf("interrupted task ownership changed during peer execution: %s, %v", state, err)
			}
			if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, l.assignment, l.outbox); err != nil || receipt["queued_message_id"] != l.queue || receipt["state"] != "SUBMITTED_UNKNOWN" {
				t.Fatalf("interrupted delivery changed during peer execution: %+v, %v", receipt, err)
			}
			continue
		}
		confirmWait(l)
	}
	if interruptTrial {
		t.Log("native interruption left the original partial file and assignment intact while the peer produced its file. The trial sent no approval response.")
		return
	}
	t.Log("two live native writer turns each produced their separately assigned file. Both then waited for native approval. The trial sent no approval response.")
	if blockerTrial {
		return
	}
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

func checkProductiveManagedRepair(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, db *store.Store, old store.Workspace, observer *productiveTaskObserver,
	assignment core.Assignment, outbox, contents string, fill func() map[string]any,
) {
	t.Helper()
	if err := db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	quarantine, err := db.RecoverStaleAssignment(grant.ProjectID, assignment.TaskID, assignment.Generation, "fixture operator observed terminal interruption and retained the isolated original worktree")
	if err != nil || quarantine["state"] != core.Blocked {
		t.Fatalf("interrupted route did not quarantine: %+v, %v", quarantine, err)
	}
	if _, err := db.ReconcileUnknownOutbox(grant.ProjectID, outbox, "settle-interrupted-writer", "fixture operator settled exact interrupted delivery under exclusive runtime custody"); err != nil {
		t.Fatal(err)
	}
	checkRecoveryView := func(expected string) {
		t.Helper()
		var context struct {
			Repairs []store.ManagedWriterRepairStatus `json:"managed_writer_repairs"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &context); err != nil || len(context.Repairs) != 1 {
			t.Fatalf("missing scoped managed repair information: %+v, %v", context, err)
		}
		item := context.Repairs[0]
		if item.State != expected || item.OutboxID != outbox || item.TurnID != observer.started.ID || item.AssignmentID != assignment.ID ||
			item.WorkspaceID != old.ID || item.Generation != assignment.Generation || (item.AttemptID != "") != (expected == "REPAIR_AUTHORIZATION_REQUIRED") {
			t.Fatalf("wrong scoped managed repair information: %+v", item)
		}
		t.Logf("scoped coordinator recovery status %s for task %s and turn %s", item.State, item.TaskID, item.TurnID)
	}
	checkRecoveryView("WRITER_ARCHIVE_REQUIRED")
	observer.conn.CloseNow()
	root := binding.Manifest.ProjectRoot
	archiveArgs := []string{"task", "archive-interrupted-writer", "--project-root", root, "--outbox", outbox,
		"--turn", observer.started.ID, "--confirm-exclusive-runtime-custody"}
	archive := func(expected string) {
		t.Helper()
		output, err := exec.CommandContext(ctx, harness, archiveArgs...).CombinedOutput()
		var result WorkerStatus
		if err != nil || json.Unmarshal(output, &result) != nil || result.Execution != expected ||
			result.Provision.NativeSessionID != observer.threadID || result.Provision.WorkspaceID != old.ID || result.Enrollment != core.SessionRetired {
			t.Fatalf("repair archive expected %s: %s, %v", expected, output, err)
		}
		t.Logf("repair archive readback: %s for worker %s and turn %s", expected, observer.threadID, observer.started.ID)
	}
	archive("OBSERVED_ARCHIVED")
	archive("ARCHIVE_RECORDED")
	checkRecoveryView("REPAIR_AUTHORIZATION_REQUIRED")
	checkProductiveWriterFile(t, observer.writerArtifact, contents)
	version, ok := quarantine["version"].(int)
	if !ok {
		t.Fatal("quarantine did not return a task version")
	}
	if repair, err := db.AuthorizeNativeTaskRepair(grant.ProjectID, assignment.TaskID, outbox, "authorize-one-native-repair",
		"fixture operator verified archive and retained partial output", version, assignment.Generation); err != nil || repair["state"] != core.Ready {
		t.Fatalf("replacement was not authorized: %+v, %v", repair, err)
	}
	gen, err := db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, gen, nil); err != nil {
		t.Fatal(err)
	}
	output, err := exec.CommandContext(ctx, harness, "workspace", "prepare", "--project-root", root, "--workspace-root", filepath.Dir(old.Directory),
		"--mission", grant.MissionID, "--workstream", old.WorkstreamID, "--base", old.BaseRevision, "--git", git, "--request-id", "replacement-worktree", "--confirm").CombinedOutput()
	var next store.Workspace
	if err != nil || json.Unmarshal(output, &next) != nil || next.ID == old.ID || next.State != "READY" {
		t.Fatalf("replacement worktree preparation failed: %s, %v", output, err)
	}
	var writer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{"request_id": "replacement-writer", "workspace_id": next.ID,
		"task_id": assignment.TaskID, "expected_version": version + 1}, &writer); err != nil || writer.State != "OBSERVED" || writer.NativeSessionID == observer.threadID {
		t.Fatalf("replacement writer provisioning failed: %+v, %v", writer, err)
	}
	replacement, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, false)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.conn.CloseNow()
	replacement.threadID, replacement.writerArtifact = writer.NativeSessionID, filepath.Join(next.Directory, filepath.Base(observer.writerArtifact))
	if err := replacement.attach(ctx, next.Directory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(replacement.writerArtifact); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replacement worktree unexpectedly started with the original partial file")
	}
	a, nextOutbox, queue := productiveTaskDispatch(t, fill(), assignment.TaskID, writer.NativeSessionID)
	if a.ID == assignment.ID || nextOutbox == outbox {
		t.Fatal("replacement reused original assignment or directive")
	}
	for replacement.completed.ID == "" {
		if _, err := replacement.receive(ctx); err != nil {
			if !errors.Is(err, errProductiveNativeApproval) && !errors.Is(err, errProductiveNativeApprovalWait) {
				t.Fatal(err)
			}
			break
		}
	}
	if replacement.started.ID == "" || replacement.fileChanges != 1 {
		t.Fatal("replacement did not produce the expected single file change")
	}
	a.Generation = assignment.Generation + 1
	if state, err := db.AssignmentTaskState(grant.ProjectID, a); err != nil || state != core.Assigned {
		t.Fatalf("replacement did not retain next assignment generation: %s, %v", state, err)
	}
	if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, a, nextOutbox); err != nil || receipt["queued_message_id"] != queue || receipt["state"] != "SUBMITTED_UNKNOWN" {
		t.Fatalf("replacement lost exact delivery: %+v, %v", receipt, err)
	}
	if prior, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox); err != nil || prior["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("original delivery disposition changed: %+v, %v", prior, err)
	}
	checkProductiveWriterFile(t, replacement.writerArtifact, contents)
	checkProductiveWriterFile(t, observer.writerArtifact, contents)
	t.Logf("replacement worktree %s writer %s turn %s assignment %s generation %d queue %s", next.ID, writer.NativeSessionID, replacement.started.ID, a.ID, a.Generation, queue)
}
