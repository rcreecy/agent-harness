//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
	"golang.org/x/sys/windows"
)

func checkCaptureSnapshotReview(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, source store.Workspace, capture store.WorkspaceArtifactCapture,
) {
	t.Helper()
	var task struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	admit := func(request, workstream string) {
		t.Helper()
		args := map[string]string{
			"request_id": request, "objective": "Independently review the preserved writer artifact in your pinned snapshot",
			"required_gate": store.IndependentReviewGate, "role": core.RoleReviewer,
		}
		if workstream != "" {
			args["workstream_id"] = workstream
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", args, &task); err != nil || task.ID == "" {
			t.Fatalf("review admission was unconfirmed: %+v, %v", task, err)
		}
	}
	admit("capture-review", source.WorkstreamID)
	target := task
	var held struct{ Version int }
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_block", map[string]any{
		"task_id": target.ID, "expected_version": target.Version, "cause": "DEPENDENCY",
		"detail": "Waiting for the exact snapshot route", "unblock_condition": "Exact snapshot is ready",
	}, &held); err != nil || held.Version != target.Version+1 {
		t.Fatalf("could not hold review before binding its snapshot: %+v, %v", held, err)
	}
	admit("unrelated-review", "")
	const tool = "coordinator_prepare_capture_snapshot"
	args := map[string]string{"request_id": "exact-capture-review", "source_workspace_id": source.ID, "review_task_id": target.ID}
	if source.WorkstreamID != "" {
		dependent, err := db.CoordinatorAdmitTaskInWorkstream(grant, "cyclic-capture-review", "Review after the source is accepted",
			store.IndependentReviewGate, core.RoleReviewer, []string{capture.TaskID}, source.WorkstreamID)
		if err != nil {
			t.Fatal(err)
		}
		args["review_task_id"] = dependent.ID
		if err := callProductiveCoordinator(ctx, control, tool, args, nil); err == nil {
			t.Fatalf("capture snapshot did not reject its source-dependent reviewer: %v", err)
		}
		args["review_task_id"] = target.ID
	}
	if source.WorkstreamID != "" {
		args["review_task_id"] = task.ID
		if err := callProductiveCoordinator(ctx, control, tool, args, nil); err == nil {
			t.Fatal("capture snapshot accepted a review task outside its named workstream")
		}
		args["review_task_id"] = target.ID
	}
	for field, value := range map[string]string{"revision": source.BaseRevision, "directory": grant.WorkspacePrepareRoot} {
		args[field] = value
		if err := callProductiveCoordinator(ctx, control, tool, args, nil); err == nil {
			t.Fatalf("capture snapshot accepted caller-controlled %s", field)
		}
		delete(args, field)
	}
	ref := func(newRevision, oldRevision string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, git, "-C", binding.Manifest.ProjectRoot, "update-ref", capture.Ref, newRevision, oldRevision)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture could not change exact ref: %s, %v", out, err)
		}
	}
	ref(source.BaseRevision, capture.Revision)
	if err := callProductiveCoordinator(ctx, control, tool, args, nil); err == nil {
		t.Fatal("capture snapshot followed a changed ref")
	}
	ref(capture.Revision, source.BaseRevision)
	var snapshot, replay store.Workspace
	if err := callProductiveCoordinator(ctx, control, tool, args, &snapshot); err != nil || snapshot.State != "READY" ||
		snapshot.BaseRevision != capture.Revision || snapshot.Strategy != "READ_ONLY_SNAPSHOT" || samePath(snapshot.Directory, source.Directory) {
		t.Fatalf("exact preserved snapshot unavailable: %+v, %v", snapshot, err)
	}
	if err := callProductiveCoordinator(ctx, control, tool, args, &replay); err != nil || replay != snapshot {
		t.Fatalf("capture snapshot replay changed its workspace: %+v, %v", replay, err)
	}
	if state, err := db.StatusForProject(target.ID, grant.ProjectID); err != nil || state["state"] != core.Blocked {
		t.Fatalf("snapshot binding released the review hold: %+v, %v", state, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", map[string]any{
		"request_id": "capture-review-held-provision", "workspace_id": snapshot.ID, "task_id": target.ID,
		"expected_version": held.Version,
	}, nil); err == nil {
		t.Fatal("snapshot reviewer provisioning bypassed the review hold")
	}
	var released struct {
		State   string
		Version int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_unblock", map[string]any{
		"task_id": target.ID, "expected_version": held.Version, "resolution": "Exact snapshot is ready and its route is pinned",
	}, &released); err != nil || released.State != core.Ready || released.Version != held.Version+1 {
		t.Fatalf("could not release the snapshot-bound review: %+v, %v", released, err)
	}
	target.Version = released.Version
	writerTarget, err := db.CommittedArtifactTarget(grant.ProjectID, capture.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	writerObservation := store.CommittedArtifactObservation{Path: capture.Path, Revision: capture.Revision, SHA256: capture.SHA256, Size: int64(len(managedCleanupFixtureContent))}
	if _, err := db.AcceptCommittedArtifact(writerTarget, writerObservation, func() error { return nil }); err == nil ||
		!strings.Contains(err.Error(), "awaiting its independent review acceptance") {
		t.Fatalf("source acceptance bypassed its pending snapshot review: %v", err)
	}
	candidate, err := db.ReserveIntegrationCandidate(store.IntegrationCandidate{
		ProjectID: grant.ProjectID, MissionID: grant.MissionID, RequestID: "capture-review-promotion-fixture",
		TargetRef: "refs/heads/agent-harness/review-fixture", TargetRevision: source.BaseRevision,
		LeftWorkspace: source.ID, LeftRevision: capture.Revision, Revision: capture.Revision, State: "PENDING",
	})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err = db.TransitionIntegrationCandidate(candidate, "READY", "")
	if err != nil {
		t.Fatal(err)
	}
	candidate, err = db.TransitionIntegrationCandidate(candidate, "VERIFIED", "fixture-git-verification")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.TransitionIntegrationCandidate(candidate, "PROMOTING", candidate.Evidence); err == nil ||
		!strings.Contains(err.Error(), "awaiting its independent review acceptance") {
		t.Fatalf("promotion intent bypassed its pending snapshot review: %v", err)
	}
	args["review_task_id"] = task.ID
	if err := callProductiveCoordinator(ctx, control, tool, args, nil); err == nil {
		t.Fatal("snapshot request was rebound to a different review task")
	}
	data, err := os.ReadFile(filepath.Join(snapshot.Directory, capture.Path))
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != capture.SHA256 {
		t.Fatalf("snapshot file did not match the preserved digest: %v", err)
	}
	var generic store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": "unrelated-reviewer"}, &generic); err != nil || generic.NativeSessionID == "" {
		t.Fatalf("could not provision unrelated reviewer: %+v, %v", generic, err)
	}
	if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, target.ID, generic.NativeSessionID, target.Version, "wrong-capture-route"); err == nil {
		t.Fatal("a generic reviewer bypassed the persisted capture snapshot route")
	}
	retire := exec.CommandContext(ctx, harness, "workspace", "retire", "--project-root", binding.Manifest.ProjectRoot, "--git", git, "--id", snapshot.ID, "--confirm")
	var retired store.Workspace
	if out, err := retire.Output(); err != nil || json.Unmarshal(out, &retired) != nil || retired.State != "REMOVED" {
		t.Fatalf("fixture could not retire the unused snapshot: %+v, %v", retired, err)
	}
	if _, _, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, target.ID, generic.NativeSessionID, target.Version, "wrong-retired-route"); err == nil {
		t.Fatal("physical removal released the pinned review task to a generic reviewer")
	}
	args["request_id"], args["review_task_id"] = "exact-capture-replacement", target.ID
	if err := callProductiveCoordinator(ctx, control, tool, args, &snapshot); err != nil || snapshot.State != "READY" || snapshot.ID == retired.ID ||
		snapshot.BaseRevision != retired.BaseRevision {
		t.Fatalf("removed snapshot could not be replaced with the same pinned capture: %+v, %v", snapshot, err)
	}
	const provision = "coordinator_provision_snapshot_reviewer"
	provisionArgs := map[string]any{"request_id": "capture-snapshot-reviewer", "workspace_id": snapshot.ID, "task_id": task.ID, "expected_version": task.Version}
	if err := callProductiveCoordinator(ctx, control, provision, provisionArgs, nil); err == nil {
		t.Fatal("captured snapshot provision accepted another review task")
	}
	provisionArgs["task_id"], provisionArgs["expected_version"] = target.ID, target.Version
	var reviewer store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, provision, provisionArgs, &reviewer); err != nil || reviewer.State != store.NativeWorkerObserved {
		t.Fatalf("capture snapshot reviewer was not provisioned: %+v, %v", reviewer, err)
	}
	var capacity struct{ Limit int }
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_concurrency", map[string]int{"expected_version": 1, "limit": 3}, &capacity); err != nil || capacity.Limit != 3 {
		t.Fatalf("could not open review capacity: %+v, %v", capacity, err)
	}
	var priority map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_set_priority", map[string]any{"task_id": target.ID, "expected_version": target.Version, "priority": 8}, &priority); err != nil {
		t.Fatal(err)
	}
	var dispatch map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "dispatch-capture-review"}, &dispatch); err != nil {
		t.Fatal(err)
	}
	if decision, _ := dispatch["decision"].(map[string]any); decision["action"] != "DISPATCH" {
		t.Fatalf("capture review did not dispatch: %s", store.Marshal(dispatch))
	}
	assignment, outbox, queue := productiveTaskDispatch(t, dispatch, target.ID, reviewer.NativeSessionID)
	assignment.Generation = 1
	delivery, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	observed, _ := delivery["task_context"].(store.DirectiveTaskContext)
	if err != nil || observed.SnapshotRevision != capture.Revision || observed.SnapshotCapture == nil ||
		*observed.SnapshotCapture != (store.DirectiveSnapshotCapture{
			SourceWorkspaceID: capture.WorkspaceID, SourceTaskID: capture.TaskID, Path: capture.Path, SHA256: capture.SHA256,
		}) {
		t.Fatalf("exact capture provenance missing from reviewer context: %+v, %v", observed, err)
	}
	t.Logf("coordinator used preserved writer fixture capture %s to prepare snapshot %s and queue reviewer %s to %s. Observed exact SHA-256 %s in the snapshot and assignment context.", capture.Revision, snapshot.ID, reviewer.NativeSessionID, queue, capture.SHA256)
	checkAcceptedSnapshotCleanup(t, ctx, harness, git, binding, db, grant, control, snapshot, reviewer, generic, assignment, outbox, queue, func(drift bool) {
		if drift {
			ref(source.BaseRevision, capture.Revision)
			return
		}
		ref(capture.Revision, source.BaseRevision)
	})
	if _, err := db.TransitionIntegrationCandidate(candidate, "PROMOTING", candidate.Evidence); err != nil {
		t.Fatalf("settled exact snapshot review did not release the promotion gate: %v", err)
	}
	admit("late-capture-review", source.WorkstreamID)
	if _, err := db.CoordinatorReserveCaptureSnapshot(grant, "late-review-fixture", source.ID, task.ID); err == nil ||
		!strings.Contains(err.Error(), "before integration promotion begins") {
		t.Fatalf("fresh review reservation crossed the durable promotion intent: %v", err)
	}
	if _, err := db.AcceptCommittedArtifact(writerTarget, writerObservation, func() error { return nil }); err != nil {
		t.Fatalf("settled exact snapshot review did not release the writer acceptance gate: %v", err)
	}
}

func checkAcceptedSnapshotCleanup(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, snapshot store.Workspace, reviewer, attester store.NativeWorkerReservation,
	assignment core.Assignment, outbox, queue string, driftSource func(bool),
) {
	t.Helper()
	cleanup := "coordinator_workspace_cleanup"
	args := map[string]any{"workspace_id": snapshot.ID, "expected_version": snapshot.Version}
	var result store.Workspace
	if err := callProductiveCoordinator(ctx, control, cleanup, args, &result); err == nil {
		t.Fatal("snapshot cleanup accepted a live unapproved reviewer")
	}
	// This anonymous runtime cannot run inference. An inert Goal turn makes
	// native terminal and archive readback independently observable.
	var goal struct{ Goal struct{ Status string } }
	if err := control.call(ctx, "thread/goal/set", map[string]string{"threadId": reviewer.NativeSessionID, "status": "active"}, &goal); err != nil || goal.Goal.Status != "active" {
		t.Fatalf("inert review turn unavailable: %+v, %v", goal, err)
	}
	var active WorkerStatus
	for range 6 {
		if err := callProductiveCoordinator(ctx, control, "coordinator_worker_status", map[string]string{"reservation_id": reviewer.ID}, &active); err != nil {
			t.Fatal(err)
		}
		if active.Observation != nil && active.Observation.Turn != nil && active.Observation.Turn.Status == "inProgress" {
			break
		}
	}
	if active.Observation == nil || active.Observation.Turn == nil || active.Observation.Turn.Status != "inProgress" {
		t.Fatal("inert reviewer exact turn was not observed")
	}
	if err := control.call(ctx, "thread/goal/set", map[string]string{"threadId": reviewer.NativeSessionID, "status": "paused"}, &goal); err != nil || goal.Goal.Status != "paused" {
		t.Fatalf("inert review Goal did not pause: %+v, %v", goal, err)
	}
	var stopped store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_reviewer", map[string]string{
		"reservation_id": reviewer.ID, "turn_id": active.Observation.Turn.ID, "request_id": "snapshot-cleanup-review-interrupt",
	}, &stopped); err != nil || stopped.State != "OBSERVED" || stopped.Observation == nil || stopped.Observation.TurnStatus != "interrupted" {
		t.Fatalf("inert reviewer was not interrupted: %+v, %v", stopped, err)
	}
	const body = "Disposable fixture review of the preserved snapshot."
	handoff, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment,
		OutboxID: outbox, QueueID: queue, Receipt: "sha256:fixture", Payload: "Synthetic review handoff for cleanup test",
		Kind: store.IndependentReviewGate, Outcome: "PASS", ReviewText: body})
	if err != nil {
		t.Fatal(err)
	}
	evidenceID := handoff["evidence_id"]
	var inventory struct {
		Reviews []store.PendingNativeReview `json:"pending_native_reviews"`
		Status  string                      `json:"pending_native_reviews_status"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &inventory); err != nil ||
		inventory.Status != "PENDING" || len(inventory.Reviews) != 1 || inventory.Reviews[0].EvidenceID != evidenceID {
		t.Fatalf("coordinator did not discover the pending review: %+v, %v", inventory, err)
	}
	var report store.NativeReviewArtifact
	if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{"task_id": assignment.TaskID, "evidence_id": evidenceID}, &report); err != nil ||
		report.SnapshotRevision != snapshot.BaseRevision || report.SnapshotWorkspaceID != snapshot.ID || report.WorkerSessionID != reviewer.NativeSessionID ||
		report.DecisionState != "AWAITING_OPERATOR_ATTESTATION" || report.Text != body {
		t.Fatalf("coordinator did not recover the exact pending review: %+v, %v", report, err)
	}
	approve := exec.CommandContext(ctx, harness, "task", "approve-review", "--project-root", binding.Manifest.ProjectRoot, "--task", assignment.TaskID,
		"--expected-version", fmt.Sprint(report.Version), "--evidence", evidenceID, "--reviewer", attester.NativeSessionID, "--revision", report.SnapshotRevision,
		"--git", git, "--review-sha256", report.SHA256, "--submitted-artifact", "--explanation", "Disposable fixture approval", "--confirm")
	if output, err := approve.CombinedOutput(); err != nil {
		t.Fatalf("fixture operator could not accept the exact snapshot review: %s, %v", output, err)
	}
	t.Logf("scoped MCP recovered pending attestation for review %s, submitting native worker %s, snapshot %s and exact revision %s", report.EvidenceID, report.WorkerSessionID, report.SnapshotWorkspaceID, report.SnapshotRevision)
	if err := callProductiveCoordinator(ctx, control, cleanup, args, &result); err == nil {
		t.Fatal("accepted review bypassed native archive custody")
	}
	var archived WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{"reservation_id": reviewer.ID}, &archived); err != nil ||
		archived.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("exact completed reviewer archive was unconfirmed: %s, %v", store.Marshal(archived), err)
	}
	driftSource(true)
	if err := callProductiveCoordinator(ctx, control, cleanup, args, &result); err == nil {
		t.Fatal("snapshot cleanup accepted a moved preservation ref")
	}
	if current, err := db.Workspace(grant.ProjectID, snapshot.ID); err != nil || current != snapshot {
		t.Fatalf("failed preservation check spent a cleanup attempt: %+v, %v", current, err)
	}
	driftSource(false)
	snapshotPath, err := windows.UTF16PtrFromString(snapshot.Directory)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an exited review whose terminal still holds the snapshot cwd.
	// Entries can be removed, but that handle prevents deleting the root.
	handle, err := windows.CreateFile(snapshotPath, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	passArgs := map[string]any{"request_id": "cleanup-accepted-snapshot", "limit": 1}
	var pass struct {
		Workspaces []struct {
			ID    string `json:"workspace_id"`
			State string `json:"state"`
		}
	}
	const passTool = "coordinator_workspace_cleanup_pass"
	err = callProductiveCoordinator(ctx, control, passTool, passArgs, &pass)
	closeErr := windows.CloseHandle(handle)
	if err != nil || closeErr != nil || len(pass.Workspaces) != 1 ||
		pass.Workspaces[0].ID != snapshot.ID || pass.Workspaces[0].State != "CLEANUP_RETRY" {
		t.Fatalf("open directory handle did not fence final removal: %+v, %v, %v", pass, err, closeErr)
	}
	if entries, err := os.ReadDir(snapshot.Directory); err != nil || len(entries) != 0 {
		t.Fatalf("partial cleanup did not leave the exact empty directory: %v, %v", entries, err)
	}
	partial, err := db.Workspace(grant.ProjectID, snapshot.ID)
	if err != nil || partial.Attempts != 1 || partial.AdminID != snapshot.AdminID {
		t.Fatalf("partial cleanup lost the original identity or attempt: %+v, %v", partial, err)
	}
	marker := filepath.Join(snapshot.Directory, "unrelated-replacement.txt")
	if err := os.WriteFile(marker, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, passTool, passArgs, &pass); err != nil ||
		len(pass.Workspaces) != 1 || pass.Workspaces[0].State != "CLEANUP_RETRY" {
		t.Fatalf("cleanup replay did not preserve the populated snapshot: %+v, %v", pass, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "unrelated" {
		t.Fatalf("cleanup replay changed the unrelated file: %q, %v", data, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	inject, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	if _, err := inject.Exec(`CREATE TRIGGER snapshot_fixture_fail_cleanup BEFORE UPDATE OF state ON workspaces
		WHEN OLD.strategy='READ_ONLY_SNAPSHOT' AND NEW.state='REMOVED' BEGIN SELECT RAISE(ABORT,'fixture cleanup readback failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, passTool, passArgs, &pass); err != nil || len(pass.Workspaces) != 1 ||
		pass.Workspaces[0].ID != snapshot.ID || pass.Workspaces[0].State != "UNCONFIRMED" {
		t.Fatalf("cleanup pass did not retain the exact interrupted removal: %+v, %v", pass, err)
	}
	if _, err := os.Lstat(snapshot.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot was not physically removed before interrupted finalization: %v", err)
	}
	if _, err := inject.Exec(`DROP TRIGGER snapshot_fixture_fail_cleanup`); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapshot.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, passTool, passArgs, &pass); err != nil || len(pass.Workspaces) != 1 ||
		pass.Workspaces[0].ID != snapshot.ID || pass.Workspaces[0].State != "UNCONFIRMED" {
		t.Fatalf("cleanup replay accepted an empty replacement directory: %+v, %v", pass, err)
	}
	if err := os.WriteFile(marker, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, passTool, passArgs, &pass); err != nil || len(pass.Workspaces) != 1 ||
		pass.Workspaces[0].ID != snapshot.ID || pass.Workspaces[0].State != "CLEANUP_RETRY" {
		t.Fatalf("cleanup replay did not preserve the occupied path: %+v, %v", pass, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "unrelated" {
		t.Fatalf("cleanup replay changed the replacement directory: %q, %v", data, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(snapshot.Directory); err != nil {
		t.Fatal(err)
	}
	driftSource(true)
	if err := callProductiveCoordinator(ctx, control, passTool, passArgs, &pass); err != nil || len(pass.Workspaces) != 1 ||
		pass.Workspaces[0].ID != snapshot.ID || pass.Workspaces[0].State != "UNCONFIRMED" {
		t.Fatalf("snapshot absence bypassed verification of its preserved source: %+v, %v", pass, err)
	}
	if pending, err := db.Workspace(grant.ProjectID, snapshot.ID); err != nil || pending.State != "CLEANUP_RETRY" || pending.Attempts != 1 {
		t.Fatalf("drifted source changed the cleanup obligation: %+v, %v", pending, err)
	}
	reconcile := exec.CommandContext(ctx, harness, "workspace", "reconcile", "--project-root", binding.Manifest.ProjectRoot, "--git", git, "--id", snapshot.ID)
	if out, err := reconcile.CombinedOutput(); err == nil || !strings.Contains(string(out), "verified source preservation") {
		t.Fatalf("CLI did not enforce source preservation on captured review recovery: %s, %v", out, err)
	}
	driftSource(false)
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var reconnect map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &reconnect); err != nil || reconnect["available"] != true {
		t.Fatalf("reconnected coordinator MCP did not start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, err := db.Workspace(grant.ProjectID, snapshot.ID)
		if err == nil && current.State == "REMOVED" && current.Attempts == 1 {
			break
		}
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("coordinator startup did not reconcile the snapshot after preservation was restored: %+v, %v", current, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := callProductiveCoordinator(ctx, control, passTool, passArgs, &pass); err != nil || len(pass.Workspaces) != 1 ||
		pass.Workspaces[0].ID != snapshot.ID || pass.Workspaces[0].State != "REMOVED" {
		t.Fatalf("cleanup pass failed to reconcile its exact original snapshot: %+v, %v", pass, err)
	}
	cleaned, err := db.Workspace(grant.ProjectID, snapshot.ID)
	if err != nil || cleaned.State != "REMOVED" || cleaned.Attempts != 1 {
		t.Fatalf("snapshot cleanup duplicated the physical attempt: %+v, %v", cleaned, err)
	}
	if stored, err := db.CoordinatorNativeReviewArtifact(grant, assignment.TaskID, evidenceID); err != nil || stored.Text != body {
		t.Fatalf("snapshot cleanup lost the retained review: %+v, %v", stored, err)
	}
	t.Logf("scoped MCP finished the original empty snapshot after a Windows directory lock cleared. Replay preserved an occupied path and refused absence confirmation during source drift. MCP startup confirmed removal after source restoration, with one recorded attempt. Submitted review %s remained readable.", evidenceID)
}

func checkNativeSnapshotReviewerPolicy(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	grant store.CoordinatorGrant, control *productiveTaskObserver, profile, revision string,
) {
	t.Helper()
	pool := filepath.Join(filepath.Dir(binding.Manifest.ProjectRoot), "snapshot-review")
	if err := os.Mkdir(pool, 0700); err != nil {
		t.Fatal(err)
	}
	operation := func(action string, args ...string) store.Workspace {
		t.Helper()
		cmd := exec.CommandContext(ctx, harness, append([]string{"workspace", action, "--project-root", binding.Manifest.ProjectRoot, "--git", git}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("snapshot workspace %s failed: %v", action, err)
		}
		var result store.Workspace
		if err := json.Unmarshal(out, &result); err != nil || result.ID == "" {
			t.Fatalf("snapshot workspace %s returned an invalid record: %v", action, err)
		}
		return result
	}
	w := operation("prepare-snapshot", "--workspace-root", pool, "--mission", grant.MissionID, "--base", revision, "--request-id", "reviewer-policy-probe", "--confirm")
	if w.State != "READY" || w.Strategy != "READ_ONLY_SNAPSHOT" {
		t.Fatalf("exact snapshot was unavailable: %+v", w)
	}
	contents, err := os.ReadFile(filepath.Join(w.Directory, productiveArtifactPath))
	if err != nil || len(contents) == 0 {
		t.Fatalf("exact snapshot fixture marker was unavailable: %v", err)
	}
	var task struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]any{
		"request_id": "reviewer-snapshot-task", "objective": "Check the pinned disposable snapshot",
		"role": core.RoleReviewer, "required_gate": store.IndependentReviewGate,
	}, &task); err != nil || task.ID == "" {
		t.Fatalf("snapshot review task was unavailable: %+v, %v", task, err)
	}
	args := map[string]any{"request_id": "reviewer-snapshot-native", "workspace_id": w.ID, "task_id": task.ID, "expected_version": task.Version}
	var result store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", args, &result); err != nil ||
		result.State != store.NativeWorkerObserved || result.NativeSessionID == "" || result.WorkspaceID != w.ID {
		t.Fatalf("snapshot reviewer provision was unavailable: %+v, %v", result, err)
	}
	var replay store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", args, &replay); err != nil ||
		replay.ID != result.ID || replay.NativeSessionID != result.NativeSessionID || replay.Fresh {
		t.Fatalf("snapshot reviewer replay changed its binding: %+v, %v", replay, err)
	}
	checked, err := nativecontrol.CheckSnapshotReviewer(ctx, grant.NativeSocket, w.Directory, profile, result.NativeSessionID)
	if err != nil || checked.State != nativecontrol.Observed || checked.Turn != nil {
		t.Fatalf("snapshot reviewer did not preserve read-only policy: %+v, %v", checked, err)
	}
	wrong, err := nativecontrol.CheckSnapshotReviewer(ctx, grant.NativeSocket, binding.Manifest.ProjectRoot, profile, result.NativeSessionID)
	if err != nil || wrong.State != nativecontrol.Mismatch {
		t.Fatalf("snapshot reviewer accepted the primary checkout: %+v, %v", wrong, err)
	}
	t.Logf("installed runtime resumed exact pinned snapshot %s at %s for reviewer %s. Observed read-only sandbox, on-request user approval, paused Goal and only two Harness handoff tools. Primary checkout binding rejected.", w.ID, revision, result.NativeSessionID)
	if cmd := exec.CommandContext(ctx, harness, "workspace", "retire", "--project-root", binding.Manifest.ProjectRoot, "--git", git, "--id", w.ID, "--confirm"); cmd.Run() == nil {
		t.Fatal("managed snapshot was destructively cleaned before native archive")
	}
	var archived WorkerStatus
	archiveArgs := map[string]string{"reservation_id": result.ID}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", archiveArgs, &archived); err != nil ||
		archived.Execution != "OBSERVED_ARCHIVED" || archived.Enrollment != core.SessionRetired {
		t.Fatalf("snapshot reviewer native archive was unconfirmed: %s, %v", store.Marshal(archived), err)
	}
	var reread WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", archiveArgs, &reread); err != nil ||
		reread.Execution != "OBSERVED_ARCHIVED" || reread.Provision.ID != result.ID {
		t.Fatalf("native archive replay changed its binding: %+v, %v", reread, err)
	}
	if retired := operation("retire", "--id", w.ID, "--confirm"); retired.State != "REMOVED" {
		t.Fatalf("archived snapshot was not removed: %+v", retired)
	}
	t.Log("coordinator MCP replayed one observed native archive. Operator-scoped custody check physically removed the snapshot only after archive. No assignment or model turn started.")

	crash := operation("prepare-snapshot", "--workspace-root", pool, "--mission", grant.MissionID, "--base", revision, "--request-id", "snapshot-checkpoint-probe", "--confirm")
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]any{
		"request_id": "snapshot-checkpoint-task", "objective": "Exercise scoped reviewer provisioning recovery", "role": core.RoleReviewer, "required_gate": store.IndependentReviewGate,
	}, &task); err != nil {
		t.Fatal(err)
	}
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(binding.Database), RawQuery: "mode=rw"}
	injection, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer injection.Close()
	if _, err := injection.Exec(`CREATE TRIGGER snapshot_fixture_finish_failure BEFORE UPDATE OF state ON native_worker_provisions
		WHEN NEW.state='OBSERVED' AND NEW.request_id='snapshot-checkpoint-native' BEGIN SELECT RAISE(ABORT,'fixture finish failure'); END`); err != nil {
		t.Fatal(err)
	}
	checkpointArgs := map[string]any{"request_id": "snapshot-checkpoint-native", "workspace_id": crash.ID, "task_id": task.ID, "expected_version": task.Version}
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", checkpointArgs, nil); err == nil {
		t.Fatal("native provisioning finalization failure was not injected")
	}
	if _, err := injection.Exec(`DROP TRIGGER snapshot_fixture_finish_failure`); err != nil {
		t.Fatal(err)
	}
	var checkpoint store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", checkpointArgs, &checkpoint); err != nil ||
		checkpoint.State != store.NativeWorkerPending || checkpoint.NativeSessionID == "" || checkpoint.Fresh {
		t.Fatalf("lost finalization did not preserve the true native identity: %+v, %v", checkpoint, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", map[string]string{"reservation_id": checkpoint.ID}, &archived); err != nil ||
		archived.Execution != "OBSERVED_ARCHIVED" || archived.Enrollment != "NOT_ENROLLED" || archived.Provision.State != store.NativeWorkerReconciled {
		t.Fatalf("checkpointed snapshot reviewer could not be archived: %s, %v", store.Marshal(archived), err)
	}
	if retired := operation("retire", "--id", crash.ID, "--confirm"); retired.State != "REMOVED" {
		t.Fatalf("checkpointed reviewer snapshot was not removed: %+v", retired)
	}
	t.Logf("injected finalization failure preserved un-enrolled native thread %s. Replay sent no new thread start. Exact archive released snapshot custody.", checkpoint.NativeSessionID)

	checkNativeSnapshotBeforeGoal(t, ctx, binding, grant, control, operation, pool, revision)

	w = operation("prepare-snapshot", "--workspace-root", pool, "--mission", grant.MissionID, "--base", revision, "--request-id", "snapshot-dispatch-probe", "--confirm")
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]any{
		"request_id": "snapshot-dispatch-task", "objective": "Read exact disposable snapshot contents", "role": core.RoleReviewer, "required_gate": store.IndependentReviewGate,
	}, &task); err != nil || task.ID == "" {
		t.Fatalf("second snapshot task was unavailable: %+v, %v", task, err)
	}
	args = map[string]any{"request_id": "snapshot-dispatch-native", "workspace_id": w.ID, "task_id": task.ID, "expected_version": task.Version}
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", args, &result); err != nil ||
		result.State != store.NativeWorkerObserved || result.NativeSessionID == "" || result.WorkspaceID != w.ID {
		t.Fatalf("second snapshot reviewer provision was unavailable: %+v, %v", result, err)
	}
	marker := filepath.Join(w.Directory, productiveArtifactPath)
	if err := os.WriteFile(marker, []byte("drift fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var wait map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "snapshot-drift-wait"}, &wait); err != nil {
		t.Fatal(err)
	}
	decision, _ := wait["decision"].(map[string]any)
	if decision["action"] != "WAIT" {
		t.Fatalf("changed snapshot was not fenced: %s", store.Marshal(wait))
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if items, _, err := db.CoordinatorNativeAssignmentInventory(ctx, grant); err != nil || len(items) != 0 {
		t.Fatalf("changed snapshot acquired an assignment: %+v, %v", items, err)
	}
	if err := os.WriteFile(marker, contents, 0600); err != nil {
		t.Fatal(err)
	}
	dispatchArgs := map[string]string{"request_id": "snapshot-dispatch-exact"}
	var dispatch map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", dispatchArgs, &dispatch); err != nil {
		t.Fatal(err)
	}
	assignment, outbox, queued := productiveTaskDispatch(t, dispatch, task.ID, result.NativeSessionID)
	items, truncated, err := db.CoordinatorNativeAssignmentInventory(ctx, grant)
	if err != nil || truncated || len(items) != 1 || items[0].AssignmentID != assignment.ID || items[0].WorkspaceID != w.ID || items[0].ReservationID != result.ID {
		t.Fatalf("exact native snapshot inventory was unconfirmed: %+v, %v", items, err)
	}
	assignment.Generation = items[0].Generation
	handoff, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outbox)
	taskContext, _ := handoff["task_context"].(store.DirectiveTaskContext)
	if err != nil || taskContext.SnapshotRevision != revision {
		t.Fatalf("directive did not preserve the pinned revision: %+v, %v", handoff, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_reconcile", dispatchArgs, &dispatch); err != nil {
		t.Fatal(err)
	}
	sameAssignment, sameOutbox, sameQueued := productiveTaskDispatch(t, dispatch, task.ID, result.NativeSessionID)
	if sameAssignment.ID != assignment.ID || sameOutbox != outbox || sameQueued != queued {
		t.Fatal("snapshot dispatch replay changed the assignment or queue receipt")
	}
	t.Logf("changed snapshot bytes prevented assignment. Restored exact files queued %s once on snapshot %s and preserved revision %s in worker context. Queue receipt only. The disposable runtime was not asked to execute a model turn.", queued, w.ID, revision)
}

func checkNativeSnapshotBeforeGoal(t *testing.T, ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, operation func(string, ...string) store.Workspace, pool, revision string,
) {
	t.Helper()
	ws := operation("prepare-snapshot", "--workspace-root", pool, "--mission", grant.MissionID, "--base", revision, "--request-id", "snapshot-before-goal", "--confirm")
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	task, err := db.CoordinatorAdmitTask(grant, "snapshot-before-goal", "Exercise checkpoint before native Goal", store.IndependentReviewGate, core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := db.ReserveSnapshotReviewer(grant, "snapshot-before-goal", ws.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		Thread struct{ ID, CWD string }
	}
	if err := control.call(ctx, "thread/start", map[string]any{
		"cwd": ws.Directory, "sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user", "ephemeral": false,
	}, &response); err != nil || response.Thread.ID == "" || !samePath(response.Thread.CWD, ws.Directory) {
		t.Fatalf("native thread/start before Goal not observed: %+v, %v", response, err)
	}
	if err := db.RecordSnapshotReviewerNativeIdentity(grant, reservation.ID, response.Thread.ID); err != nil {
		t.Fatal(err)
	}
	frame, err := control.requestFrame(ctx, "thread/turns/list", map[string]any{"threadId": response.Thread.ID, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("empty synthetic thread turn-list response error: %.512s", frame.Error)
	if obligation, err := db.WorkspaceCleanupObligation(ws); err != nil || obligation != "NATIVE_REVIEWER_ARCHIVE_REQUIRED" {
		t.Fatalf("unconfirmed archive for empty thread lost custody: %q, %v", obligation, err)
	}
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(binding.Database), RawQuery: "mode=rw"}
	injection, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer injection.Close()
	if _, err := injection.Exec(`CREATE TRIGGER snapshot_fixture_archive_failure BEFORE INSERT ON snapshot_reviewer_archive_attempts
		BEGIN SELECT RAISE(ABORT,'fixture archive reservation failure'); END`); err != nil {
		t.Fatal(err)
	}
	archiveArgs := map[string]string{"reservation_id": reservation.ID}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", archiveArgs, nil); err == nil {
		t.Fatal("archive reservation failure was not injected after paused Goal materialization")
	}
	if _, route, err := db.SnapshotReviewerForArchive(grant, reservation.ID); err != nil || !route.GoalAttempted || route.Archived {
		t.Fatalf("interruption lost the Goal write fence or falsely recorded archive: %+v, %v", route, err)
	}
	if obligation, err := db.WorkspaceCleanupObligation(ws); err != nil || obligation != "NATIVE_REVIEWER_ARCHIVE_REQUIRED" {
		t.Fatalf("interrupted archive released custody: %q, %v", obligation, err)
	}
	if _, err := injection.Exec(`DROP TRIGGER snapshot_fixture_archive_failure`); err != nil {
		t.Fatal(err)
	}
	var archived WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", archiveArgs, &archived); err != nil ||
		archived.Execution != "OBSERVED_ARCHIVED" || archived.Enrollment != "NOT_ENROLLED" || archived.Provision.NativeSessionID != response.Thread.ID {
		_, route, _ := db.SnapshotReviewerForArchive(grant, reservation.ID)
		t.Fatalf("exact retirement through Harness-owned paused Goal materialization was unconfirmed (attempted %t): %s, %v", route.GoalAttempted, store.Marshal(archived), err)
	}
	if _, route, err := db.SnapshotReviewerForArchive(grant, reservation.ID); err != nil || !route.GoalCheckpoint || !route.GoalAttempted || !route.Archived {
		t.Fatalf("native retirement lost the durable Goal and archive history: %+v, %v", route, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", archiveArgs, &archived); err != nil || archived.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("checkpointed retirement replay was unconfirmed: %s, %v", store.Marshal(archived), err)
	}
	if retired := operation("retire", "--id", ws.ID, "--confirm"); retired.State != "REMOVED" {
		t.Fatalf("recovered snapshot was not removed: %+v", retired)
	}
	t.Logf("MCP retirement reserved one paused Goal for checkpointed native thread %s. An injected archive reservation error retained custody. Replay confirmed that Goal, archived once, and released exact physical cleanup. No model turn started.", response.Thread.ID)
}
