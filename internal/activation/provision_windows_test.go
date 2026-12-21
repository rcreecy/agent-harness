//go:build windows

package activation

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
	"golang.org/x/sys/windows"
)

func TestProvisionDelegatedReviewerThroughIsolatedSocket(t *testing.T) {
	codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	if codex == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX for the isolated Windows Codex probe")
	}
	if err := nativecontrol.ValidateExecutable(codex); err != nil {
		t.Fatal(err)
	}
	lab, err := os.MkdirTemp("", "ahr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if filepath.Dir(lab) == filepath.Clean(os.TempDir()) && strings.HasPrefix(filepath.Base(lab), "ahr-") {
			_ = os.RemoveAll(lab)
		}
	})
	workspace, home, socketDir := filepath.Join(lab, "repo"), filepath.Join(lab, "codex"), filepath.Join(lab, "s")
	for _, dir := range []string{workspace, home, socketDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid := user.User.Sid
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(socketDir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		sid, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, "a.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	process := exec.CommandContext(ctx, codex, "app-server", "--listen", "unix://"+socket, "--disable", "apps", "--disable", "hooks", "--disable", "plugins",
		"-c", `cli_auth_credentials_store="file"`, "-c", `openai_base_url="http://127.0.0.1:0/v1"`)
	process.Dir = workspace
	for _, key := range []string{"SystemRoot", "WINDIR", "COMSPEC", "PATH", "PATHEXT"} {
		if value := os.Getenv(key); value != "" {
			process.Env = append(process.Env, key+"="+value)
		}
	}
	process.Env = append(process.Env, "CODEX_HOME="+home, "TEMP="+lab, "TMP="+lab, "LOCALAPPDATA="+lab)
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = process.Process.Kill()
		_ = process.Wait()
	}()
	started := time.Now().Add(5 * time.Second)
	for nativecontrol.ValidateControlSocket(socket) != nil {
		if time.Now().After(started) {
			t.Fatal("isolated Codex did not create its private local socket")
		}
		time.Sleep(25 * time.Millisecond)
	}
	nativeCoordinator, err := nativecontrol.ProvisionPaused(ctx, socket, workspace)
	if err != nil || nativeCoordinator.State != nativecontrol.Observed {
		t.Fatalf("could not establish the disposable native coordinator: %v, %v", nativeCoordinator, err)
	}
	t.Setenv("LOCALAPPDATA", filepath.Join(lab, "harness"))
	bootstrap, err := Bootstrap(workspace, "disposable")
	if err != nil {
		t.Fatal(err)
	}
	enrollment, err := SelfEnroll(bootstrap.Manifest, nativeCoordinator.ThreadID, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(bootstrap.Manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	binding, err := BindCoordinator(workspace)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	plan, err := db.IssueCoordinatorInitializationGrant(binding.Manifest.ProjectID, nativeCoordinator.ThreadID, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorInitializeMission(plan, "lab-objective", "verify native reviewer provisioning"); err != nil {
		t.Fatal(err)
	}
	retryProbe := os.Getenv("AGENT_HARNESS_NATIVE_RETRY_TEST") == "1"
	parallelProbe := os.Getenv("AGENT_HARNESS_NATIVE_PARALLEL_TEST") == "1"
	if parallelProbe && retryProbe {
		t.Fatal("select a single native dispatch fixture")
	}
	var dispatchExecutable string
	if retryProbe || parallelProbe {
		dispatchExecutable = codex
	}
	ceiling := 2
	if parallelProbe {
		ceiling = 3
	}
	grant, err := db.IssueCoordinatorRuntimeGrant(plan.ProjectID, plan.MissionID, plan.SessionID, plan.Version, ceiling, dispatchExecutable, socket)
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("AGENT_HARNESS_SCHEDULER_ROUTE_PROBE") == "1" {
		// The coordinator was provisioned in the project root. A queue
		// binding to this session alone does not prove the delegated cwd.
		if err := checkSchedulerCoordinator(ctx, binding, grant, socket); err == nil {
			t.Fatal("a coordinator in the project root passed the delegated workspace check")
		}
		delegated := binding.Workspace(grant.Version)
		if err := os.Mkdir(delegated, 0700); err != nil {
			t.Fatal(err)
		}
		thread, err := nativecontrol.ProvisionPaused(ctx, socket, delegated)
		if err != nil || thread.State != nativecontrol.Observed {
			t.Fatalf("disposable delegated coordinator: %+v, %v", thread, err)
		}
		grant.SessionID = thread.ThreadID
		if err := checkSchedulerCoordinator(ctx, binding, grant, socket); err != nil {
			t.Fatal(err)
		}
		if err := checkSchedulerCoordinator(ctx, binding, grant, filepath.Join(socketDir, "missing.sock")); err == nil {
			t.Fatal("unavailable runtime passed scheduler route verification")
		}
		t.Logf("private native probe rejected root workspace and unavailable socket, and identified delegated coordinator %s at generation %d", thread.ThreadID, grant.Version)
		return
	}
	first, err := ProvisionDelegatedReviewer(binding, grant, "reviewer-request")
	if err != nil || first.State != "OBSERVED" || first.NativeSessionID == "" || strings.EqualFold(first.NativeSessionID, nativeCoordinator.ThreadID) {
		t.Fatalf("unexpected reviewer provisioning: %v, %v", first, err)
	}
	replay, err := ProvisionDelegatedReviewer(binding, grant, "reviewer-request")
	if err != nil || replay.Fresh || replay.NativeSessionID != first.NativeSessionID {
		t.Fatalf("native provisioning replay changed the outcome: %v, %v", replay, err)
	}
	if err := db.RequireEnrolledRole(plan.ProjectID, first.NativeSessionID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	observed, err := nativecontrol.Inspect(ctx, socket, workspace, first.NativeSessionID)
	if err != nil || observed.State != nativecontrol.Observed || observed.Goal == nil || observed.Goal.Status != "paused" || observed.Goal.TokensUsed != 0 {
		t.Fatalf("reviewer runtime state diverged: %v, %v", observed, err)
	}
	quiescence, err := nativecontrol.InspectQuiescentWorker(ctx, socket, workspace, first.NativeSessionID)
	if err != nil || quiescence.State != nativecontrol.Mismatch || quiescence.Reason != "archive_requires_worker_with_terminal_turn" {
		t.Fatalf("native review repair preflight did not refuse a reviewer without a terminal turn: %+v, %v", quiescence, err)
	}
	t.Logf("quiescence preflight refused idle reviewer %s without terminal turn: %s", first.NativeSessionID, quiescence.Reason)
	status, err := InspectDelegatedWorker(binding, grant, first.ID)
	if err != nil || status.Enrollment != core.SessionEnrolled || status.Execution != "OBSERVED_IDLE" ||
		status.Observation == nil || status.Observation.Goal == nil || status.Observation.Goal.Status != "paused" {
		t.Fatalf("delegated runtime inspection diverged: %+v, %v", status, err)
	}
	if _, err := InspectDelegatedWorker(binding, grant, nativeCoordinator.ThreadID); err == nil {
		t.Fatal("worker inspection accepted an unrelated native thread UUID")
	}
	editGoal := func(path, session, objective string, budget int64) (nativecontrol.GoalEditResult, error) {
		return nativecontrol.SetPausedGoal(ctx, path, workspace, session, objective, budget)
	}
	const objective = "Review the disposable assignment when explicitly dispatched."
	edit, err := db.PauseNativeGoal(grant, "goal-edit-request", first.NativeSessionID, objective, 120, editGoal)
	if err != nil || edit.State != "OBSERVED" || edit.Observation == nil || edit.Observation.Goal == nil ||
		edit.Observation.Goal.TokenBudget == nil || *edit.Observation.Goal.TokenBudget != 120 || edit.Observation.Goal.TokensUsed != 0 {
		t.Fatalf("durable reviewer Goal edit diverged from native readback: %+v, %v", edit, err)
	}
	editReplay, err := db.PauseNativeGoal(grant, "goal-edit-request", first.NativeSessionID, objective, 120,
		func(string, string, string, int64) (nativecontrol.GoalEditResult, error) {
			t.Fatal("Goal edit replay reached the native runtime")
			return nativecontrol.GoalEditResult{}, nil
		})
	if err != nil || !editReplay.Replayed || editReplay.State != edit.State {
		t.Fatalf("durable native Goal replay lost its result: %+v, %v", editReplay, err)
	}
	if parallelProbe {
		t.Setenv("CODEX_HOME", home)
		probeThreeNativeAssignments(t, db, binding, grant, first)
	} else if retryProbe {
		t.Setenv("CODEX_HOME", home)
		probeReviewerDispatchHold(t, ctx, db, binding.Manifest, grant, first)
		probeReviewerPrelaunchRetry(t, ctx, db, binding.Manifest, grant, first.NativeSessionID, lab)
	} else if os.Getenv("AGENT_HARNESS_NATIVE_QUEUE_TEST") == "1" {
		t.Setenv("CODEX_HOME", home)
		queued, err := nativequeue.QueueAtSocket(ctx, codex, first.NativeSessionID,
			"Disposable read-only delivery sentinel. No files should be changed.", socket)
		if err != nil || queued.QueuedID == "" {
			t.Fatalf("native socket queue did not return a correlated message ID: %v", err)
		}
		t.Log("Runtime returned a queued message ID for the exact disposable reviewer. Execution remains unconfirmed.")
	}
	retiredRead, err := inspectDelegatedWorker(binding, grant, first.ID,
		func(ctx context.Context, socketPath, cwd, threadID string) (nativecontrol.Inspection, error) {
			observation, err := nativecontrol.Inspect(ctx, socketPath, cwd, threadID)
			if err != nil || observation.State != nativecontrol.Observed {
				t.Fatalf("could not observe the reviewer before revocation: %+v, %v", observation, err)
			}
			if _, err := db.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
				t.Fatal(err)
			}
			return observation, nil
		})
	if err == nil || retiredRead.Observation != nil {
		t.Fatalf("revoked grant received an in-flight native observation: %+v, %v", retiredRead, err)
	}
}

func probeThreeNativeAssignments(t *testing.T, db *store.Store, binding CoordinatorBinding, grant store.CoordinatorGrant, first store.NativeWorkerReservation) {
	t.Helper()
	workers := map[string]bool{first.NativeSessionID: true}
	for _, request := range []string{"parallel-reviewer-2", "parallel-reviewer-3"} {
		worker, err := ProvisionDelegatedReviewer(binding, grant, request)
		if err != nil || worker.State != store.NativeWorkerObserved || workers[worker.NativeSessionID] {
			t.Fatalf("could not provision a distinct parallel reviewer: %+v %v", worker, err)
		}
		workers[worker.NativeSessionID] = true
	}
	if _, err := db.CoordinatorSetConcurrency(grant, 1, 3); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"fixture-a", "fixture-b", "fixture-c", "fixture-at-capacity"} {
		stream, err := db.CoordinatorCreateWorkstream(grant, name+"-stream", name, "Independent disposable review lane")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.CoordinatorAdmitTaskInWorkstream(grant, name+"-task", "Read-only disposable delivery sentinel", "TEST", core.RoleReviewer, nil, stream.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Only activation inputs are fixtures. Submission uses the actual isolated
	// runtime, and continuation opens the existing database on every pass.
	manifest := binding.Manifest
	manifest.DispatchMode, manifest.RollbackOwner = "ACTIVE", "fixture operator;procedure=stop the disposable server"
	manifest.CanaryVerified, manifest.TaskCanaryVerified = true, true
	manifest.NativeDelivery, manifest.Scheduler = "PASS", "PASS"
	seenWorkers, seenTasks, seenQueues := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var firstQueue string
	for _, request := range []string{"parallel-dispatch-a", "parallel-dispatch-b", "parallel-dispatch-c"} {
		result, err := ContinueDelegatedMission(manifest, grant, request)
		if err != nil {
			t.Fatal(err)
		}
		decision, _ := result["decision"].(map[string]any)
		dispatch, _ := decision["dispatch"].(map[string]any)
		items, _ := dispatch["results"].([]map[string]any)
		if len(items) != 1 {
			t.Fatalf("expected one native submission: %+v", result)
		}
		item := items[0]
		worker, _ := item["session_id"].(string)
		task, _ := item["task_id"].(string)
		queued, _ := item["queued_message_id"].(string)
		if item["state"] != "SUBMITTED_UNKNOWN" || !workers[worker] || seenWorkers[worker] || task == "" || seenTasks[task] || queued == "" || seenQueues[queued] {
			t.Fatalf("unexpected or duplicate native submission: %+v", item)
		}
		seenWorkers[worker], seenTasks[task], seenQueues[queued] = true, true, true
		if firstQueue == "" {
			firstQueue = queued
		}
		t.Logf("anonymous native submission task %s worker %s queue %s", task, worker, queued)
	}
	replayed, err := ContinueDelegatedMission(manifest, grant, "parallel-dispatch-a")
	if err != nil || !strings.Contains(store.Marshal(replayed), firstQueue) {
		t.Fatalf("replay did not return the original native queue ID: %v, %v", replayed, err)
	}
	for _, request := range []string{"parallel-at-capacity", "parallel-at-capacity-again"} {
		result, err := ContinueDelegatedMission(manifest, grant, request)
		if err != nil {
			t.Fatal(err)
		}
		decision, _ := result["decision"].(map[string]any)
		if decision["action"] != "WAIT" || decision["reason"] != "assignment capacity is exhausted" {
			t.Fatalf("capacity case did not wait: %+v", decision)
		}
	}
	view, err := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || view.TaskStates[core.Assigned] != 3 || view.TaskStates[core.Ready] != 1 ||
		view.AssignmentCapacity["live_assignments"] != 3 || view.NativeDelivery.States["SUBMITTED_UNKNOWN"] != 3 {
		t.Fatalf("unexpected durable assignments after replay and repeated capacity checks: %+v, %v", view, err)
	}
}

func probeReviewerDispatchHold(t *testing.T, ctx context.Context, db *store.Store, manifest Manifest, grant store.CoordinatorGrant, reviewer store.NativeWorkerReservation) {
	t.Helper()
	hold, err := db.CoordinatorSetWorkerDispatchHold(grant, reviewer.ID, 0, true)
	if err != nil || !hold.Held || hold.Version != 1 {
		t.Fatalf("could not hold the exact native reviewer from future dispatch: %+v, %v", hold, err)
	}
	if pool, err := db.UnassignedBoundNativeWorkers(grant, core.RoleReviewer); err != nil || len(pool) != 0 {
		t.Fatalf("held reviewer remained eligible: %v, %v", pool, err)
	}
	native, err := nativecontrol.Inspect(ctx, grant.NativeSocket, manifest.ProjectRoot, reviewer.NativeSessionID)
	if err != nil || native.State != nativecontrol.Observed || native.Thread == nil || native.Thread.Status != "idle" ||
		native.Goal == nil || native.Goal.Status != "paused" || native.Goal.TokensUsed != 0 {
		t.Fatalf("held reviewer native execution changed: %+v, %v", native, err)
	}
	if released, err := db.CoordinatorSetWorkerDispatchHold(grant, reviewer.ID, hold.Version, false); err != nil || released.Held || released.Version != 2 {
		t.Fatalf("could not re-enable the exact reviewer: %+v, %v", released, err)
	}
	if pool, err := db.UnassignedBoundNativeWorkers(grant, core.RoleReviewer); err != nil || len(pool) != 1 || pool[0] != reviewer.NativeSessionID {
		t.Fatalf("released reviewer did not recover eligibility: %v, %v", pool, err)
	}
	t.Logf("hold and release changed dispatch eligibility while native reviewer %s stayed idle with its Goal paused", reviewer.NativeSessionID)
}

func probeReviewerPrelaunchRetry(t *testing.T, ctx context.Context, db *store.Store, manifest Manifest, grant store.CoordinatorGrant, reviewer, lab string) {
	t.Helper()
	task, err := db.CoordinatorAdmitTask(grant, "retry-probe-task", "Disposable retry receipt sentinel", "TEST", core.RoleReviewer, nil)
	if err != nil {
		t.Fatal(err)
	}
	const cooperative = "anonymous-probe-cooperative-reviewer"
	if _, _, err := db.RegisterProvisionalSession(cooperative, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ClaimIdempotentForProject(task.ID, grant.ProjectID, cooperative, task.Version, "retry-probe-other-route"); err == nil {
		t.Fatal("a provisional reviewer claimed work from the bound native route")
	}
	assignment, outbox, objective, err := db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, reviewer, task.Version, "retry-probe-first")
	if err != nil {
		t.Fatal(err)
	}
	_, failedSend := nativequeue.Queue(ctx, filepath.Join(lab, "missing.exe"), reviewer, objective)
	if !nativequeue.NotStarted(failedSend) {
		t.Fatalf("expected a confirmed prelaunch failure, got %v", failedSend)
	}
	if err := db.RecordDefiniteDirectiveFailure(grant.ProjectID, assignment, outbox, failedSend); err != nil {
		t.Fatal(err)
	}
	// Only the activation input is a fixture. The retry issues one actual native
	// queue request against the empty disposable profile with inference disabled.
	manifest.DispatchMode, manifest.RollbackOwner = "ACTIVE", "fixture operator;procedure=stop the disposable server"
	manifest.CanaryVerified, manifest.TaskCanaryVerified = true, true
	manifest.NativeDelivery, manifest.Scheduler = "PASS", "PASS"
	const request = "retry-probe-second"
	first, err := RetryDelegatedDirective(manifest, grant, outbox, request)
	queuedID, _ := first["queued_message_id"].(string)
	if err != nil || queuedID == "" || first["outbox_id"] != outbox || first["state"] != "SUBMITTED_UNKNOWN" || first["replayed"] != false {
		t.Fatalf("native retry did not return the exact queue disposition: %v, %v", first, err)
	}
	replay, err := RetryDelegatedDirective(manifest, grant, outbox, request)
	if err != nil || replay["replayed"] != true || replay["queued_message_id"] != queuedID || replay["task_id"] != task.ID {
		t.Fatalf("native retry replay changed the effect: %v, %v", replay, err)
	}
	if _, err := RetryDelegatedDirective(manifest, grant, outbox, "retry-probe-extra"); err == nil {
		t.Fatal("second retry was available after native queue acknowledged the reserved retry")
	}
	t.Logf("anonymous runtime acknowledged one retry for reviewer %s, outbox %s, queue %s; replay preserved the receipt", reviewer, outbox, queuedID)
}

func TestManagedWriterReloadChecksRegistrationAndLocalConfiguration(t *testing.T) {
	root := t.TempDir()
	project, worktree, profile := filepath.Join(root, "repo"), filepath.Join(root, "work"), filepath.Join(root, "profile")
	admin := filepath.Join(project, ".git", "worktrees", "work")
	for _, path := range []string{admin, worktree, profile} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	m := Manifest{ProjectID: "test", ProjectRoot: project, StateRoot: filepath.Join(root, "state"), ArtifactRoot: filepath.Join(root, "artifacts")}
	w := store.Workspace{ID: "work", AdminID: "work", State: "READY", ProjectID: "test", Directory: worktree, Repository: project,
		Strategy: "GIT_WORKTREE", BaseRevision: strings.Repeat("a", 40)}
	head := filepath.Join(admin, "HEAD")
	advanced := strings.Repeat("b", 40)
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		filepath.Join(worktree, ".git"):             "gitdir: " + filepath.ToSlash(admin),
		filepath.Join(admin, "gitdir"):              filepath.ToSlash(filepath.Join(worktree, ".git")),
		filepath.Join(admin, "commondir"):           "../..",
		filepath.Join(admin, "locked"):              "AgentHarness workspace work",
		filepath.Join(admin, "agent-harness-owner"): "AgentHarness workspace work",
		head: advanced,
	} {
		write(path, content)
	}
	if err := ValidateManagedWriterReload(m, w, profile); err != nil {
		t.Fatalf("reload rejected an advanced detached writer: %v", err)
	}
	if err := ValidateManagedWriterWorkspace(m, w, profile); err == nil {
		t.Fatal("dispatch approved an unpinned base HEAD")
	}
	write(head, "ref: refs/heads/main")
	if err := ValidateManagedWriterReload(m, w, profile); err == nil {
		t.Fatal("reload approved a symbolic worktree HEAD")
	}
	write(head, advanced)
	write(filepath.Join(worktree, ".mcp.json"), "{}")
	if err := ValidateManagedWriterReload(m, w, profile); err == nil || !strings.Contains(err.Error(), "unreviewed local Codex configuration") {
		t.Fatalf("reload approved unreviewed local configuration: %v", err)
	}
}
