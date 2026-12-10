//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func checkProductiveCaptureReview(t *testing.T, ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant, control *productiveTaskObserver) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const path = "writer-review-proof.txt"
	content := "Project review marker " + core.NewID() + "\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	objective := fmt.Sprintf("First use apply_patch to create %s in cwd with exactly %q. Then call task_delivery_status and task_complete_native_handoff. Use kind COMMITTED_ARTIFACT and outcome PASS. Edit only that file. No shell or networking.", path, content)
	_, task, err := db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, objective, core.RoleImplementation, path, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	var w store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "productive-capture-worktree"}, &w); err != nil || w.State != "READY" {
		t.Fatalf("productive writer workspace unavailable: %+v, %v", w, err)
	}
	var writer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{
		"request_id": "productive-capture-writer", "workspace_id": w.ID, "task_id": task.ID, "expected_version": task.Version,
	}, &writer); err != nil || writer.State != store.NativeWorkerObserved {
		t.Fatalf("productive native writer unavailable: %+v, %v", writer, err)
	}
	observer, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, false)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.conn.CloseNow()
	observer.threadID, observer.writerArtifact = writer.NativeSessionID, filepath.Join(w.Directory, path)
	if err := observer.attach(ctx, w.Directory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(observer.writerArtifact); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the productive fixture file must be absent before the native turn")
	}
	dispatch := func(request, taskID, session string) (core.Assignment, string, string) {
		t.Helper()
		var response map[string]any
		if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": request}, &response); err != nil {
			t.Fatal(err)
		}
		a, outbox, queue := productiveTaskDispatch(t, response, taskID, session)
		a.Generation = 1
		return a, outbox, queue
	}
	assignment, outbox, queue := dispatch("dispatch-productive-writer", task.ID, writer.NativeSessionID)
	for observer.completed.ID == "" {
		if _, err := observer.receive(ctx); err != nil {
			if !errors.Is(err, errProductiveNativeApprovalWait) && !errors.Is(err, errProductiveNativeApproval) {
				t.Fatal(err)
			}
			break
		}
	}
	if observer.started.ID == "" || observer.fileChanges != 1 {
		t.Fatal("native writer did not make the exact assigned file change")
	}
	checkProductiveWriterFile(t, observer.writerArtifact, content)
	if _, err := os.Lstat(filepath.Join(binding.Manifest.ProjectRoot, path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("writer file escaped into the primary checkout")
	}
	if observer.completed.ID == "" {
		var wait WorkerStatus
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": writer.ID}, &wait); err != nil ||
			wait.Execution != "WAITING_ON_APPROVAL" || wait.Observation == nil || wait.Observation.Turn == nil || wait.Observation.Turn.ID != observer.started.ID {
			t.Fatalf("writer approval wait was not independently confirmed: %s, %v", store.Marshal(wait), err)
		}
		var interrupted store.NativeInterruptAttempt
		if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", map[string]string{
			"reservation_id": writer.ID, "turn_id": observer.started.ID, "request_id": "interrupt-productive-capture-writer",
		}, &interrupted); err != nil || interrupted.State != "OBSERVED" || interrupted.Observation == nil || interrupted.Observation.TurnStatus != "interrupted" {
			t.Fatalf("writer interruption unavailable: %+v, %v", interrupted, err)
		}
		if quiet, err := nativecontrol.InspectQuiescentManagedWriter(ctx, grant.NativeSocket, w.Directory, grant.WritableCodexProfile, writer.NativeSessionID); err != nil ||
			quiet.State != nativecontrol.Observed || quiet.Turn == nil || quiet.Turn.ID != observer.started.ID || quiet.Turn.Status != "interrupted" {
			t.Fatalf("exact managed writer did not become quiescent: %+v, %v", quiet, err)
		}
		if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox); err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != queue {
			t.Fatalf("interrupt changed the unconfirmed writer receipt: %+v, %v", receipt, err)
		}
		checkProductiveWriterFile(t, observer.writerArtifact, content)
		if _, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment, OutboxID: outbox,
			QueueID: queue, Receipt: "sha256:" + digest, Payload: "LAB FIXTURE BRIDGE after observed writer interruption. No native approval received.",
			Kind: "TEST", Outcome: "UNKNOWN", Digest: "sha256:" + digest}); err != nil {
			t.Fatal(err)
		}
		t.Logf("writer %s turn %s produced observed bytes and stopped at native approval. Exact interrupted turn and SUBMITTED_UNKNOWN queue %s confirmed. The lab recorded an explicitly synthetic UNKNOWN handoff. No approval answered.", writer.NativeSessionID, observer.started.ID, queue)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var capture store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": w.ID, "task_id": task.ID, "expected_version": target.Version,
	}, &capture); err != nil || capture.State != "PRESERVED" || capture.SHA256 != digest || capture.AssignmentID != assignment.ID {
		t.Fatalf("could not preserve actual writer bytes: %+v, %v", capture, err)
	}
	var review struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]string{
		"request_id": "productive-capture-review-task", "role": core.RoleReviewer, "required_gate": store.IndependentReviewGate,
		"objective": "Before any MCP call, run exactly Get-Content -LiteralPath writer-review-proof.txt to inspect the assigned snapshot. Then call task_delivery_status. Review whether the file has one line beginning with Project review marker and a UUID. Use no other shell command and never modify files.",
	}, &review); err != nil || review.ID == "" {
		t.Fatalf("productive review admission unavailable: %+v, %v", review, err)
	}
	var snapshot store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", map[string]string{
		"request_id": "prepare-productive-capture", "source_workspace_id": w.ID, "review_task_id": review.ID,
	}, &snapshot); err != nil || snapshot.BaseRevision != capture.Revision || snapshot.State != "READY" {
		t.Fatalf("could not prepare actual writer bytes for review: %+v, %v", snapshot, err)
	}
	checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, path), content)
	var reviewer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", map[string]any{
		"request_id": "productive-snapshot-reviewer", "workspace_id": snapshot.ID, "task_id": review.ID, "expected_version": review.Version,
	}, &reviewer); err != nil || reviewer.State != store.NativeWorkerObserved || reviewer.NativeSessionID == writer.NativeSessionID {
		t.Fatalf("could not provision distinct reviewer: %+v, %v", reviewer, err)
	}
	reviewObserver, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, false)
	if err != nil {
		t.Fatal(err)
	}
	defer reviewObserver.conn.CloseNow()
	reviewObserver.threadID, reviewObserver.reviewArtifact, reviewObserver.reviewBytes = reviewer.NativeSessionID, filepath.Join(snapshot.Directory, path), content
	if err := reviewObserver.attach(ctx, snapshot.Directory); err != nil {
		t.Fatal(err)
	}
	if checked, err := nativecontrol.CheckSnapshotReviewer(ctx, grant.NativeSocket, snapshot.Directory, grant.SnapshotReviewerProfile, reviewer.NativeSessionID); err != nil || checked.State != nativecontrol.Observed {
		t.Fatalf("reviewer policy unconfirmed: %+v, %v", checked, err)
	}
	reviewAssignment, reviewOutbox, reviewQueue := dispatch("dispatch-productive-capture-review", review.ID, reviewer.NativeSessionID)
	for reviewObserver.completed.ID == "" {
		if _, err := reviewObserver.receive(ctx); err != nil {
			if !errors.Is(err, errProductiveNativeApprovalWait) && !errors.Is(err, errProductiveNativeApproval) {
				t.Fatal(err)
			}
			break
		}
	}
	var reviewStatus WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": reviewer.ID}, &reviewStatus); err != nil ||
		reviewStatus.Execution != "WAITING_ON_APPROVAL" || reviewStatus.Observation == nil || reviewStatus.Observation.Turn == nil ||
		reviewStatus.Observation.Turn.ID != reviewObserver.started.ID || reviewStatus.Observation.Turn.Status != "inProgress" || reviewObserver.completed.ID != "" {
		t.Fatalf("the exact native review turn was not independently confirmed: %s, %v", store.Marshal(reviewStatus), err)
	}
	if reviewObserver.reviewReads != 1 {
		t.Fatalf("native reviewer reached the approval boundary with %d confirmed file reads", reviewObserver.reviewReads)
	}
	approvalInspect, err := connectProductiveTaskObserverWithCapabilities(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer approvalInspect.conn.CloseNow()
	var itemPage struct {
		Data []struct {
			TurnID string
			Item   productiveTaskItem
		}
		NextCursor *string
	}
	itemReadErr := approvalInspect.call(ctx, "thread/items/list", map[string]any{
		"threadId": reviewer.NativeSessionID, "turnId": reviewObserver.started.ID, "limit": 1, "sortDirection": "desc",
		"deferOutput": map[string]bool{"commandExecution": true, "mcpToolCall": true},
	}, &itemPage)
	if itemReadErr == nil && len(itemPage.Data) == 1 && itemPage.Data[0].TurnID == reviewObserver.started.ID {
		item := itemPage.Data[0].Item
		t.Logf("fresh exact-turn latest item diagnostic: type=%s server=%s tool=%s status=%s", item.Type, item.Server, item.Tool, item.Status)
	} else {
		t.Logf("fresh exact-turn latest item diagnostic unavailable: count=%d error=%v", len(itemPage.Data), itemReadErr)
	}
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil {
		t.Fatal(err)
	}
	var correlated bool
	for _, item := range inventory.Assignments {
		if item.AssignmentID == reviewAssignment.ID {
			correlated = item.TaskID == review.ID && item.NativeSessionID == reviewer.NativeSessionID && item.TurnID == reviewObserver.started.ID &&
				item.Execution == "WAITING_ON_APPROVAL" && item.NativeInteraction == "NATIVE_CLIENT_REQUIRED" && item.DeliveryState == "SUBMITTED_UNKNOWN"
		}
	}
	if inventory.Truncated || !correlated {
		t.Fatalf("a fresh scoped MCP inventory did not confirm the reviewer's native wait: %s", store.Marshal(inventory))
	}
	t.Logf("scoped coordinator inventory correlated exact current assignment %s to the native worker and turn and reported NATIVE_CLIENT_REQUIRED without a prompt payload", reviewAssignment.ID)
	if got, err := db.AssignmentTaskState(grant.ProjectID, reviewAssignment); err != nil || got != core.Assigned {
		t.Fatalf("native reviewer did not retain its live unaccepted assignment: %q, %v", got, err)
	}
	if got, err := db.AssignmentTaskState(grant.ProjectID, assignment); err != nil || got != core.Verifying {
		t.Fatalf("writer was accepted or lost its preserved handoff: %q, %v", got, err)
	}
	if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, reviewAssignment, reviewOutbox); err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != reviewQueue {
		t.Fatalf("review receipt was not the exact unapproved delivery: %+v, %v", receipt, err)
	}
	state, err := db.DirectiveStatusForWorker(grant.ProjectID, reviewAssignment, reviewOutbox)
	read, _ := state["task_context"].(store.DirectiveTaskContext)
	if err != nil || read.SnapshotRevision != capture.Revision || read.SnapshotCapture == nil ||
		*read.SnapshotCapture != (store.DirectiveSnapshotCapture{SourceTaskID: task.ID, Path: path, SHA256: digest}) {
		t.Fatalf("reviewer durable context differed from the preserved writer output: %+v, %v", read, err)
	}
	t.Logf("isolated reviewer %s turn %s, queue %s, snapshot %s, revision %s and source SHA-256 %s. Confirmed exact native file reads %d, runtime %s, no manual approval responses or independent acceptance.",
		reviewer.NativeSessionID, reviewObserver.started.ID, reviewQueue, snapshot.ID, capture.Revision, capture.SHA256, reviewObserver.reviewReads, reviewStatus.Execution)
}

func exactFixtureReadCommand(command, file string) bool {
	command = strings.TrimSpace(command)
	if executable, script, wrapped := strings.Cut(command, " -Command "); wrapped {
		if !strings.HasPrefix(executable, `"`) || !strings.HasSuffix(executable, `"`) ||
			len(executable) < 3 || len(script) < 2 ||
			!strings.HasPrefix(script, "'") || !strings.HasSuffix(script, "'") {
			return false
		}
		executable = executable[1 : len(executable)-1]
		if !filepath.IsAbs(executable) || strings.ContainsAny(executable, "\"\r\n\x00") || !strings.EqualFold(filepath.Base(executable), "pwsh.exe") {
			return false
		}
		command = script[1 : len(script)-1]
	}
	const prefix = "Get-Content -LiteralPath "
	return command == prefix+file || command == prefix+"'"+file+"'" || command == prefix+`"`+file+`"`
}

func matchesFixtureReadOutput(output, expected string) bool {
	if len(output) > 4096 {
		return false
	}
	// PowerShell and the native shell adapter can add framing. Require the
	// exact unique fixture line, without attributing framing to the file.
	want := strings.TrimSuffix(expected, "\n")
	matches := 0
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSuffix(line, "\r") == want {
			matches++
		}
	}
	return matches == 1
}

func TestExactFixtureReadEvidence(t *testing.T) {
	const file = "writer-review-proof.txt"
	const script = "Get-Content -LiteralPath " + file
	const shell = `"C:\Program Files\PowerShell\pwsh.exe" -Command `
	for _, allowed := range []string{script, shell + "'" + script + "'"} {
		if !exactFixtureReadCommand(allowed, file) {
			t.Errorf("rejected exact fixture read %q", allowed)
		}
	}
	for _, refused := range []string{`"other" & ` + shell + "'" + script + "'", shell + "'" + script + "; Get-Location'", shell + "'", script + " | Out-String"} {
		if exactFixtureReadCommand(refused, file) {
			t.Errorf("admitted compound or changed fixture read %q", refused)
		}
	}
	if !matchesFixtureReadOutput("Output:\r\nmarker\r\n", "marker\n") || matchesFixtureReadOutput("prefix marker suffix\n", "marker\n") ||
		matchesFixtureReadOutput("marker\nmarker\n", "marker\n") {
		t.Fatal("native fixture read evidence accepted missing, altered or duplicated line")
	}
}
