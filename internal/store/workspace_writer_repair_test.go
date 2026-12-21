package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

func TestCompletedUnhandedArtifactWriterRepair(t *testing.T) {
	for _, strategy := range []string{"ARTIFACT_DIRECTORY", "GIT_WORKTREE"} {
		t.Run(strategy, func(t *testing.T) { testCompletedUnhandedArtifactWriterRepair(t, strategy, false) })
	}
	t.Run("recovered prior Git start", func(t *testing.T) { testCompletedUnhandedArtifactWriterRepair(t, "GIT_WORKTREE", true) })
}

func testCompletedUnhandedArtifactWriterRepair(t *testing.T, strategy string, recoveredPrior bool) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters, grant.AllowArtifactWorkspace = true, true
	grant.AllowTeamArtifactAdmission, grant.AllowWorkspaceCapture = true, true
	grant.AllowManagedRetirement = true
	grant.WritableCodexProfile, grant.WorkspacePrepareRoot = t.TempDir(), t.TempDir()
	grant.WorkspacePrepareBase, grant.ArtifactGitExecutable = strings.Repeat("a", 40), grant.CodexExecutable
	grant = issueNativeWorkerFixture(t, f.db, grant)
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "writer", 0, AgentDefinitionInput{
		Role: core.RoleImplementation, Description: "Writer", Instructions: "Write a draft."})
	if err != nil {
		t.Fatal(err)
	}
	stage := TeamStage{
		ID: "draft", Role: core.RoleImplementation, Objective: "Draft the guide", Gate: IndependentReviewGate,
		AgentDefinition: &profile.AgentDefinitionRef, FreshWorkspace: "ARTIFACT_DIRECTORY", RequiredShare: "DELIVERABLE"}
	if strategy == "GIT_WORKTREE" {
		stage.Gate, stage.FreshWorkspace, stage.RequiredShare = CommittedArtifactGate, "", ""
		stage.Artifact = &TeamStageArtifact{Path: "fixture.go", ExpectedSHA256: strings.Repeat("a", 64)}
	}
	flow, err := f.db.CoordinatorPublishTeamDefinition(grant, "draft", 0, []TeamStage{stage})
	if err != nil {
		t.Fatal(err)
	}
	team, err := f.db.CoordinatorInstantiateTeam(grant, "draft", TeamInstanceInput{Name: "draft", DefinitionName: flow.Name, DefinitionVersion: flow.Version, Objective: "Draft a guide"})
	if err != nil {
		t.Fatal(err)
	}
	task := team.Stages[0]
	prepare := func(request string) Workspace {
		t.Helper()
		w, err := f.db.CoordinatorReserveWorkspace(grant, "", "repo", request, strategy)
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "PROVISIONING", "", "")
		if err != nil {
			t.Fatal(err)
		}
		adminID := w.ID
		if strategy == "ARTIFACT_DIRECTORY" {
			w, err = f.db.RecordWorkspaceDirectory(w, "fixture-identity-"+request)
			if err != nil {
				t.Fatal(err)
			}
			adminID = w.AdminID
		}
		w, err = f.db.TransitionWorkspace(w, "READY", adminID, "")
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := prepare("writer")
	worker, err := f.db.ReserveFreshWriter(grant, "writer", w.ID, task.TaskID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	worker, err = f.db.FinishNativeWorker(grant, worker.ID, NativeWorkerObserved, workerFixtureUUID)
	if err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := f.db.ClaimFreshExecution(grant, worker, task.TaskID, task.Version,
		func(core.Assignment, string, string, bool) string { return "fixture draft" })
	if err != nil {
		t.Fatal(err)
	}
	if recoveredPrior {
		if err := f.db.SetOutboxState(outbox, "UNKNOWN"); err != nil {
			t.Fatal(err)
		}
		grant.Version++
		tx, err := f.db.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := writeCoordinatorGrant(tx, grant, "COORDINATOR_GRANT_ISSUED", "fixture same-route replacement"); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		original, err := f.db.FreshRecoveryTarget(grant, worker.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.RecordRecoveredFreshStart(grant, original, fixtureInterruptTurn); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := f.db.RecordFreshExecutionStart(worker.ID, outbox, fixtureInterruptTurn); err != nil {
			t.Fatal(err)
		}
	}
	items, more, err := f.db.CoordinatorNativeAssignmentInventory(context.Background(), grant)
	if err != nil || more || len(items) != 1 || !items[0].ArtifactHandoffMissing || items[0].StartedTurnID != fixtureInterruptTurn {
		t.Fatalf("missing exact draft handoff readback: %+v %v", items, err)
	}
	if items, _, err := f.db.CoordinatorManagedWriterRepairs(grant); err != nil || len(items) != 0 {
		t.Fatalf("unobserved active writer advertised as quarantined repair: %+v %v", items, err)
	}
	checkRepairView := func(state, attempt string) {
		t.Helper()
		items, more, err := f.db.CoordinatorManagedWriterRepairs(grant)
		if err != nil || more || len(items) != 1 || !items[0].UnhandedArtifact || items[0].State != state ||
			items[0].OutboxID != outbox || items[0].TurnID != fixtureInterruptTurn || items[0].AttemptID != attempt || items[0].AssignmentID != a.ID {
			t.Fatalf("expected %s exact terminal repair readback: %+v %v", state, items, err)
		}
	}
	recovery, err := f.db.RecoverStaleAssignment(grant.ProjectID, task.TaskID, a.Generation, "fixture terminal observation")
	if err != nil {
		t.Fatal(err)
	}
	version := recovery["version"].(int)
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	checkRepairView("DIRECTIVE_DISPOSITION_REQUIRED", "")
	if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, true); err == nil {
		t.Fatal("unsettled directive allowed archival")
	}
	if strategy == "GIT_WORKTREE" {
		if err := f.db.ArchivedUnhandedWorkspaceCleanup(w, outbox); err == nil {
			t.Fatal("unhanded clean release allowed before verified archive")
		}
	}
	if _, err := f.db.ReconcileUnknownOutbox(grant.ProjectID, outbox, "disposed", "fixture inspected completed turn without handoff"); err != nil {
		t.Fatal(err)
	}
	if recoveredPrior {
		if _, err := f.db.db.Exec(`UPDATE events SET kind='FIXTURE_HIDDEN_RECOVERY' WHERE kind='FRESH_EXECUTION_START_RECOVERED'`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, true); err == nil {
			t.Fatal("replacement archive without exact recovered receipt event was allowed")
		}
		if _, err := f.db.db.Exec(`UPDATE events SET kind='FRESH_EXECUTION_START_RECOVERED' WHERE kind='FIXTURE_HIDDEN_RECOVERY'`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.db.Exec(`INSERT INTO runtime_state(key,value) VALUES('restore_pending','1')`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, true); err == nil {
			t.Fatal("replacement archive was permitted under restore fence")
		}
		if _, err := f.db.db.Exec(`DELETE FROM runtime_state WHERE key='restore_pending'`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.db.Exec(`UPDATE workspace_writer_runtime_routes SET socket_path='foreign' WHERE reservation_id=?`, worker.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, true); err == nil {
			t.Fatal("replacement archive was permitted on a changed runtime route")
		}
		if _, err := f.db.db.Exec(`UPDATE workspace_writer_runtime_routes SET socket_path=? WHERE reservation_id=?`, grant.NativeSocket, worker.ID); err != nil {
			t.Fatal(err)
		}
	}
	checkRepairView("WRITER_ARCHIVE_REQUIRED", "")
	repair := func() (map[string]any, error) {
		return f.db.AuthorizeNativeTaskRepair(grant.ProjectID, task.TaskID, outbox, "repair", "fixture disposition", version, a.Generation)
	}
	if _, err := repair(); err == nil {
		t.Fatal("repair without archive allowed")
	}
	for _, invalid := range []struct {
		turn     string
		terminal bool
	}{{fixtureSecondInterruptTurn, true}, {fixtureInterruptTurn, false}} {
		if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, invalid.turn, invalid.terminal); err == nil {
			t.Fatal("incorrect turn or archive mode allowed")
		}
	}
	read := func() (ManagedWriterRepair, error) {
		return f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, true)
	}
	target, err := read()
	if err != nil || target.Workspace.ID != w.ID || !target.TerminalUnhanded {
		t.Fatalf("terminal target: %+v %v", target, err)
	}
	if strategy == "GIT_WORKTREE" {
		if _, err := f.db.db.Exec(`INSERT INTO workspace_candidates(workspace_id,revision,git_ref,state,created_at)
			VALUES(?,?,?,'PENDING','fixture')`, w.ID, strings.Repeat("b", 40), "refs/agent-harness/candidates/"+w.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := read(); err == nil {
			t.Fatal("unhanded repair ignored a pending Git candidate")
		}
		if _, err := f.db.db.Exec(`DELETE FROM workspace_candidates WHERE workspace_id=?`, w.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.db.db.Exec(`INSERT INTO checkpoints(id,task_id,assignment_id,generation,payload,created_at) VALUES('fixture',?,?,?,'{}','fixture')`, a.TaskID, a.ID, a.Generation); err != nil {
		t.Fatal(err)
	}
	if _, err := read(); err == nil {
		t.Fatal("checkpoint was ignored")
	}
	if items, _, err := f.db.CoordinatorManagedWriterRepairs(grant); err != nil || len(items) != 0 {
		t.Fatalf("checkpoint-bearing writer advertised as unhanded repair: %+v %v", items, err)
	}
	if _, err := f.db.db.Exec(`DELETE FROM checkpoints WHERE id='fixture'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, true); err == nil {
		t.Fatal("adopted unreserved archive")
	}
	target.Attempt, err = f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, false)
	if err != nil || target.Attempt == "" {
		t.Fatalf("reserve: %+v %v", target, err)
	}
	f.reopen(t)
	checkRepairView("ARCHIVE_READBACK_REQUIRED", target.Attempt)
	if replay, err := f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, false); err != nil || replay != "" {
		t.Fatalf("archive resent: %q %v", replay, err)
	}
	if err := f.db.FinishManagedWriterRepairArchiveWithLockHeld(target); err != nil {
		t.Fatal(err)
	}
	if current, err := read(); err != nil || !current.Archived {
		t.Fatalf("archive not retained: %+v %v", current, err)
	}
	checkRepairView("REPAIR_AUTHORIZATION_REQUIRED", target.Attempt)
	previous := grant
	grant = issueNativeWorkerFixture(t, f.db, grant)
	checkRepairView("REPAIR_AUTHORIZATION_REQUIRED", target.Attempt)
	if _, _, err := f.db.CoordinatorManagedWriterRepairs(previous); err == nil {
		t.Fatal("displaced coordinator retained artifact repair readback")
	}
	if obligation, err := f.db.WorkspaceWriterObligation(w); err != nil || !obligation {
		t.Fatalf("draft custody lost: %v %v", obligation, err)
	}
	if _, err := f.db.TransitionWorkspace(w, "CLEANUP_PENDING", w.AdminID, ""); err == nil {
		t.Fatal("unaccepted draft cleanup was allowed")
	}
	if strategy == "GIT_WORKTREE" {
		if err := f.db.ArchivedUnhandedWorkspaceCleanup(w, core.NewID()); err == nil {
			t.Fatal("unhanded release accepted a foreign directive")
		}
		if err := f.db.ArchivedUnhandedWorkspaceCleanup(w, outbox); err != nil {
			t.Fatal(err)
		}
		pending, err := f.db.TransitionArchivedUnhandedWorkspaceCleanup(w, "CLEANUP_PENDING", "fixture clean base", outbox)
		if err != nil || pending.Attempts != 1 {
			t.Fatalf("protected cleanup intent not recorded: %+v %v", pending, err)
		}
		if _, err := f.db.TransitionWorkspace(pending, "REMOVED", pending.AdminID, ""); err == nil {
			t.Fatal("generic path finalized protected unhanded cleanup")
		}
		f.reopen(t)
		removed, err := f.db.TransitionArchivedUnhandedWorkspaceCleanup(pending, "REMOVED", "fixture independently observed absence", outbox)
		if err != nil || removed.State != "REMOVED" || removed.Attempts != 1 {
			t.Fatalf("cleanup did not preserve exact attempt after reopen: %+v %v", removed, err)
		}
		if historical, err := read(); err != nil || !historical.Archived || historical.Workspace.ID != w.ID {
			t.Fatalf("clean release lost original archive: %+v %v", historical, err)
		}
	}
	if repaired, err := repair(); err != nil || repaired["state"] != core.Ready {
		t.Fatalf("repair: %+v %v", repaired, err)
	}
	gen, err := f.db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, gen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveFreshWriter(grant, "reuse", w.ID, task.TaskID, version+1); err == nil {
		t.Fatal("old draft workspace reused")
	}
	next := prepare("new")
	newWorker, err := f.db.ReserveFreshWriter(grant, "new", next.ID, task.TaskID, version+1)
	if err != nil {
		t.Fatal(err)
	}
	newWorker, err = f.db.FinishNativeWorker(grant, newWorker.ID, NativeWorkerObserved, "d2345678-abcd-7abc-8abc-123456789abc")
	if err != nil {
		t.Fatal(err)
	}
	newAssignment, newOutbox, _, err := f.db.ClaimFreshExecution(grant, newWorker, task.TaskID, version+1,
		func(core.Assignment, string, string, bool) string { return "fixture replacement" })
	if err != nil || newAssignment.Generation != a.Generation+1 || newOutbox == outbox {
		t.Fatalf("fresh repair: %+v %v", newAssignment, err)
	}
	if historical, err := read(); err != nil || !historical.Archived {
		t.Fatalf("archive replay after repair: %+v %v", historical, err)
	}
	if items, _, err := f.db.CoordinatorManagedWriterRepairs(grant); err != nil || len(items) != 0 {
		t.Fatalf("old repair advertised after replacement: %+v %v", items, err)
	}
}

func TestManagedWriterRepairReleasesOnlyArchivedTaskRoute(t *testing.T) {
	for _, tc := range []struct {
		name         string
		legacyRepair bool
		abandon      bool
	}{
		{name: "archive replay", abandon: true},
		{name: "upgrade after old authorization", legacyRepair: true},
	} {
		t.Run(tc.name, func(t *testing.T) { checkManagedWriterRepairRoute(t, tc.legacyRepair, tc.abandon) })
	}
}

func checkManagedWriterRepairRoute(t *testing.T, legacyRepair, abandon bool) {
	t.Helper()
	f := newWorkerHoldFixture(t)
	grant := f.grant
	grant.WorkspaceWriters, grant.AllowWriterInterrupt = true, true
	grant.WritableCodexProfile = filepath.Join(t.TempDir(), "private-profile")
	grant.ArtifactGitExecutable = grant.CodexExecutable
	grant = issueNativeWorkerFixture(t, f.db, grant)
	prepare := func(name string) Workspace {
		t.Helper()
		w, err := f.db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), name)
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "PROVISIONING", "", "")
		if err != nil {
			t.Fatal(err)
		}
		w, err = f.db.TransitionWorkspace(w, "READY", w.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	old, next := prepare("old"), prepare("new")
	_, task, err := f.db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Replace stopped writer once", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := f.db.ReserveWorkspaceWriter(grant, "old", old.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.FinishNativeWorker(grant, worker.ID, NativeWorkerObserved, workerFixtureUUID); err != nil {
		t.Fatal(err)
	}
	a, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, workerFixtureUUID, task.Version, "old")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetOutboxSubmittedUnknown(outbox, "old-queue"); err != nil {
		t.Fatal(err)
	}
	readback, more, err := f.db.CoordinatorManagedAssignments(grant)
	if err != nil || more || len(readback) != 1 || readback[0].AssignmentID != a.ID || readback[0].SessionID != a.SessionID ||
		readback[0].WorkspaceID != old.ID || readback[0].DeliveryState != "SUBMITTED_UNKNOWN" {
		t.Fatalf("scoped managed assignment missing: %+v, %v", readback, err)
	}
	foreign := grant
	foreign.MissionID = "foreign-mission"
	if _, _, err := f.db.CoordinatorManagedAssignments(foreign); err == nil {
		t.Fatal("foreign mission binding read a managed assignment")
	}
	if _, err := f.db.CoordinatorInterruptWriter(grant, worker.ID, fixtureInterruptTurn, "stop", func() error { return nil },
		func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
			return observedInterrupt(thread, turn), nil
		}); err != nil {
		t.Fatal(err)
	}
	assertRecoveryView := func(viewGrant CoordinatorGrant, expectedState, attempt string) {
		t.Helper()
		rows, more, err := f.db.CoordinatorManagedWriterRepairs(viewGrant)
		if err != nil || more || len(rows) != 1 || rows[0].State != expectedState || rows[0].AttemptID != attempt ||
			rows[0].AssignmentID != a.ID || rows[0].WorkspaceID != old.ID || rows[0].TaskID != task.ID || rows[0].Generation != a.Generation ||
			rows[0].OutboxID != outbox || rows[0].TurnID != fixtureInterruptTurn {
			t.Fatalf("expected %s exact repair readback: %+v %v", expectedState, rows, err)
		}
	}
	assertRecoveryView(grant, "INTERRUPTED_ASSIGNMENT_RETAINED", "")
	recovery, err := f.db.RecoverStaleAssignment(grant.ProjectID, task.ID, a.Generation, "operator confirmed exact interrupt")
	if err != nil || recovery["state"] != core.Blocked {
		t.Fatalf("quarantine failed: %+v, %v", recovery, err)
	}
	version := recovery["version"].(int)
	if items, _, err := f.db.CoordinatorManagedAssignments(grant); err != nil || len(items) != 0 {
		t.Fatalf("quarantined assignment still listed as owned: %+v, %v", items, err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	assertRecoveryView(grant, "DIRECTIVE_DISPOSITION_REQUIRED", "")
	if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, false); err == nil {
		t.Fatal("unsettled directive authorized a repair archive")
	}
	if _, err := f.db.ReconcileUnknownOutbox(grant.ProjectID, outbox, "disposed", "operator settled the exact interrupted directive"); err != nil {
		t.Fatal(err)
	}
	assertRecoveryView(grant, "WRITER_ARCHIVE_REQUIRED", "")
	if _, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureSecondInterruptTurn, false); err == nil {
		t.Fatal("wrong turn authorized a repair archive")
	}
	repair := func() (map[string]any, error) {
		return f.db.AuthorizeNativeTaskRepair(grant.ProjectID, task.ID, outbox, "repair", "operator inspected old workspace", version, a.Generation)
	}
	if _, err := repair(); err == nil {
		t.Fatal("repair released an unarchived worker")
	}
	if legacyRepair {
		// A previous binary could consume the generation's repair budget even
		// though the old worktree route still prevented any dispatch.
		if _, err := f.db.db.Exec(`UPDATE tasks SET state='READY',version=version+1 WHERE id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.db.Exec(`UPDATE task_blockers SET resolved_at='fixture',resolution='fixture' WHERE task_id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.db.Exec(`INSERT INTO native_task_repairs(outbox_id,assignment_id,task_id,project_id,generation,expected_version,request_id,reason,response)
			VALUES(?,?,?,?,?,?,?,?,?)`, outbox, a.ID, task.ID, grant.ProjectID, a.Generation, version, "repair", "operator inspected old workspace", `{"state":"READY"}`); err != nil {
			t.Fatal(err)
		}
	}
	target, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, false)
	if err != nil || target.Workspace.ID != old.ID || target.Worker.ID != worker.ID {
		t.Fatalf("wrong archive target: %+v, %v", target, err)
	}
	if _, err := f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, true); err == nil {
		t.Fatal("unreserved native archive was adopted")
	}
	attempt, err := f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, false)
	if err != nil || attempt == "" {
		t.Fatalf("archive reservation failed: %q, %v", attempt, err)
	}
	target.Attempt = attempt
	f.reopen(t)
	assertRecoveryView(grant, "ARCHIVE_READBACK_REQUIRED", attempt)
	if legacyRepair {
		previous := grant
		grant = issueNativeWorkerFixture(t, f.db, grant)
		assertRecoveryView(grant, "ARCHIVE_READBACK_REQUIRED", attempt)
		if _, _, err := f.db.CoordinatorManagedWriterRepairs(previous); err == nil {
			t.Fatal("displaced coordinator retained repair readback")
		}
		if err := f.db.AbandonManagedWriterRepairArchiveWithLockHeld(target); err == nil {
			t.Fatal("replacement grant enabled abandonment of the original attempt")
		}
	}
	if _, err := repair(); err == nil && !legacyRepair {
		t.Fatal("unconfirmed archive released the route after restart")
	}
	if replay, err := f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, false); err != nil || replay != "" {
		t.Fatalf("uncertain archive was resubmittable: %q, %v", replay, err)
	}
	if abandon {
		if err := f.db.AbandonManagedWriterRepairArchiveWithLockHeld(target); err != nil {
			t.Fatal(err)
		}
		if _, err := repair(); err == nil {
			t.Fatal("abandoned archive released an unarchived worker")
		}
		abandoned := target
		target.Attempt = ""
		fresh, err := f.db.ReserveManagedWriterRepairArchiveWithLockHeld(target, false)
		if err != nil || fresh == "" || fresh == abandoned.Attempt {
			t.Fatalf("fresh operator attempt after abandonment failed: %q, %v", fresh, err)
		}
		target.Attempt = fresh
		if err := f.db.AbandonManagedWriterRepairArchiveWithLockHeld(abandoned); err == nil {
			t.Fatal("stale abandonment canceled a newer archive attempt")
		}
	}
	if err := f.db.FinishManagedWriterRepairArchiveWithLockHeld(target); err != nil {
		t.Fatal(err)
	}
	if !legacyRepair {
		assertRecoveryView(grant, "REPAIR_AUTHORIZATION_REQUIRED", target.Attempt)
	}
	if err := f.db.EnrollSessionForProjectRole(workerFixtureUUID, grant.ProjectID, core.RoleImplementation); err == nil {
		t.Fatal("archived repair worker was reenrolled")
	}
	if result, err := repair(); err != nil || result["state"] != core.Ready {
		t.Fatalf("exact repair failed: %+v, %v", result, err)
	}
	if replay, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, fixtureInterruptTurn, false); err != nil || !replay.Archived {
		t.Fatalf("archive replay changed after task repair: %+v, %v", replay, err)
	}
	gen, err := f.db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, gen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReserveWorkspaceWriter(grant, "reuse-old", old.ID, task.ID, version+1); err == nil {
		t.Fatal("old workspace became eligible for a new writer")
	}
	newWorker, err := f.db.ReserveWorkspaceWriter(grant, "replacement", next.ID, task.ID, version+1)
	if err != nil {
		t.Fatal(err)
	}
	const session = "d2345678-abcd-7abc-8abc-123456789abc"
	if _, err := f.db.FinishNativeWorker(grant, newWorker.ID, NativeWorkerObserved, session); err != nil {
		t.Fatal(err)
	}
	newAssignment, newOutbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, session, version+1, "new")
	if err != nil || newAssignment.Generation != a.Generation+1 || newOutbox == outbox {
		t.Fatalf("replacement generation was not established: %+v, %v", newAssignment, err)
	}
	if oldDelivery, err := f.db.HistoricalDirectiveStatus(grant.ProjectID, a, outbox); err != nil || oldDelivery["state"] != "RECONCILED_UNKNOWN" || oldDelivery["assignment_id"] != a.ID {
		t.Fatalf("old delivery history changed: %+v, %v", oldDelivery, err)
	}
	var oldQueue string
	if err := f.db.db.QueryRow(`SELECT json_extract(payload,'$.queued_message_id') FROM outbox WHERE id=?`, outbox).Scan(&oldQueue); err != nil || oldQueue != "old-queue" {
		t.Fatalf("original persisted queue identity changed: %s, %v", oldQueue, err)
	}
	if obligation, err := f.db.WorkspaceWriterObligation(old); err != nil || !obligation {
		t.Fatalf("old workspace lost its writer obligation: %v, %v", obligation, err)
	}
	if _, err := f.db.TransitionWorkspace(old, "CLEANUP_PENDING", old.AdminID, ""); err == nil {
		t.Fatal("repair authorized unsafe old workspace removal")
	}
	if items, more, err := f.db.CoordinatorManagedWriterRepairs(grant); err != nil || more || len(items) != 0 {
		t.Fatalf("resolved repair still reported actionable: %+v, %v", items, err)
	}
	if legacyRepair {
		return
	}
	if err := f.db.SetOutboxSubmittedUnknown(newOutbox, "second-queue"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorInterruptWriter(grant, newWorker.ID, fixtureSecondInterruptTurn, "stop-second", func() error { return nil },
		func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
			return observedInterrupt(thread, turn), nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RecoverStaleAssignment(grant.ProjectID, task.ID, newAssignment.Generation, "operator confirmed second interrupt"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.ReconcileUnknownOutbox(grant.ProjectID, newOutbox, "disposed-second", "operator checked second delivery"); err != nil {
		t.Fatal(err)
	}
	second, err := f.db.ManagedWriterRepairForArchive(grant.ProjectID, newOutbox, fixtureSecondInterruptTurn, false)
	if err != nil {
		t.Fatal(err)
	}
	second.Attempt, err = f.db.ReserveManagedWriterRepairArchiveWithLockHeld(second, false)
	if err != nil || second.Attempt == "" {
		t.Fatalf("second archive reservation: %s, %v", second.Attempt, err)
	}
	if err := f.db.FinishManagedWriterRepairArchiveWithLockHeld(second); err != nil {
		t.Fatal(err)
	}
	items, more, err := f.db.CoordinatorManagedWriterRepairs(grant)
	if err != nil || more || len(items) != 1 || items[0].State != "REPAIR_BUDGET_EXHAUSTED" || items[0].Generation != newAssignment.Generation {
		t.Fatalf("exhausted repair was advertised as actionable: %+v, %v", items, err)
	}
}
