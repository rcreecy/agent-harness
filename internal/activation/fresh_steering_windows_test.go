package activation

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func checkFreshWorkstreamSteering(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, base string,
) {
	t.Helper()
	call := func(tool string, args any, result any) {
		t.Helper()
		if err := callProductiveCoordinator(ctx, control, tool, args, result); err != nil {
			t.Fatal(err)
		}
	}
	deny := func(tool string, args any, reason string) {
		t.Helper()
		var response map[string]any
		if err := callProductiveCoordinator(ctx, control, tool, args, &response); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("%s did not report %q: %+v, %v", tool, reason, response, err)
		}
	}
	budget := func(used int) {
		t.Helper()
		b, err := db.CoordinatorNativeWorkerProvisionBudget(grant)
		if err != nil || b.Limit != 2 || b.Used != used {
			t.Fatalf("expected %d of two provision attempts used: %+v, %v", used, b, err)
		}
	}
	plan := func(state string, count int) []store.FreshWorkItem {
		t.Helper()
		var result struct {
			Work store.FreshWork `json:"fresh_work"`
		}
		call("coordinator_context", map[string]string{}, &result)
		if result.Work.State != state || len(result.Work.Tasks) != count || result.Work.Truncated {
			t.Fatalf("fresh work context did not report %s with %d tasks: %+v", state, count, result.Work)
		}
		return result.Work.Tasks
	}
	publishLane := func(name, role, strategy string, count int) store.TeamInstance {
		t.Helper()
		var stream store.Workstream
		call("coordinator_workstream_create", map[string]string{"request_id": name, "name": name, "objective": "Bound one independent fixture lane"}, &stream)
		var profile store.AgentDefinition
		call("coordinator_agent_publish", map[string]any{"name": name, "expected_version": 0, "role": role,
			"description": "Fixture specialist", "instructions": "Operate only in the assigned disposable workspace."}, &profile)
		stage := store.TeamStage{ID: "first", Objective: "Perform a bounded fixture operation", Role: role, Gate: store.IndependentReviewGate,
			AgentDefinition: &profile.AgentDefinitionRef, FreshWorkspace: strategy}
		if strategy == "ARTIFACT_DIRECTORY" {
			stage.RequiredShare = "DELIVERABLE"
		}
		stages := []store.TeamStage{stage}
		if count == 2 {
			stage.ID = "second"
			stages = append(stages, stage)
		}
		var def store.TeamDefinition
		call("coordinator_team_publish", map[string]any{"name": name, "expected_version": 0, "stages": stages}, &def)
		var team store.TeamInstance
		call("coordinator_team_instantiate", map[string]any{"request_id": name, "name": name, "definition_name": def.Name,
			"definition_version": def.Version, "objective": "Exercise independent workstream steering", "workstream_id": stream.ID}, &team)
		if len(team.Stages) != count || team.WorkstreamID != stream.ID {
			t.Fatalf("unexpected team route: %+v", team)
		}
		return team
	}
	writer := publishLane("writing-lane", core.RoleImplementation, "ARTIFACT_DIRECTORY", 2)
	reviewer := publishLane("review-lane", core.RoleReviewer, "READ_ONLY_SNAPSHOT", 1)
	plan("READY", 3)
	prepareWriter := func(stage store.TeamStageTask) map[string]any {
		t.Helper()
		var workspace store.Workspace
		call("coordinator_workspace_prepare", map[string]string{"request_id": stage.TaskID, "strategy": "ARTIFACT_DIRECTORY",
			"workstream_id": writer.WorkstreamID}, &workspace)
		return map[string]any{"request_id": stage.TaskID, "workspace_id": workspace.ID, "task_id": stage.TaskID, "expected_version": stage.Version}
	}
	selected := prepareWriter(writer.Stages[0])
	waiting := prepareWriter(writer.Stages[1])
	const launchWriter = "coordinator_launch_fresh_writer"
	hold := func(version int, held bool) {
		t.Helper()
		var result store.WorkstreamHold
		call("coordinator_workstream_set_hold", map[string]any{"workstream_id": writer.WorkstreamID, "expected_version": version, "held": held}, &result)
		if result.Held != held || result.Version != version+1 {
			t.Fatalf("hold did not change the workstream policy: %+v", result)
		}
	}
	setState := func(state string) {
		t.Helper()
		call("coordinator_team_set_state", map[string]any{"team_id": writer.ID, "expected_version": writer.Lifecycle.Version, "state": state}, &writer)
		if writer.Lifecycle.State != state {
			t.Fatalf("team state did not change: %+v", writer)
		}
	}
	hold(0, true)
	deny(launchWriter, selected, "workstream is held")
	if items := plan("READY", 1); items[0].TaskID != reviewer.Stages[0].TaskID || items[0].WorkspaceStrategy != "READ_ONLY_SNAPSHOT" {
		t.Fatalf("workstream hold hid the healthy review peer: %+v", items)
	}
	hold(1, false)
	setState(core.MissionPaused)
	deny(launchWriter, selected, "team is held")
	plan("READY", 1)
	var blocked, unblocked struct {
		Version int
		State   string
	}
	call("coordinator_task_block", map[string]any{"task_id": selected["task_id"], "expected_version": selected["expected_version"],
		"cause": "fixture hold", "detail": "Check the selected writer", "unblock_condition": "Operator resumes selection"}, &blocked)
	readBlockers := func() store.MissionProgress {
		t.Helper()
		var result struct {
			Progress store.MissionProgress `json:"mission_progress"`
		}
		call("coordinator_context", map[string]string{}, &result)
		return result.Progress
	}
	blockers := readBlockers().TaskBlockers
	if blockers.Truncated || len(blockers.Items) != 1 || blockers.Items[0].TaskID != selected["task_id"] ||
		blockers.Items[0].TaskVersion != blocked.Version || blockers.Items[0].WorkstreamID != writer.WorkstreamID ||
		blockers.Items[0].Cause != "fixture hold" || blockers.Items[0].UnblockCondition != "Operator resumes selection" {
		t.Fatalf("coordinator did not recover the current writer blocker: %+v", blockers)
	}
	call("coordinator_task_unblock", map[string]any{"task_id": selected["task_id"], "expected_version": blocked.Version,
		"resolution": "Fixture hold resolved"}, &unblocked)
	if blocked.State != core.Blocked || unblocked.State != core.Ready || unblocked.Version != blocked.Version+1 {
		t.Fatalf("individual task hold lost its state transition: %+v, %+v", blocked, unblocked)
	}
	if blockers := readBlockers().TaskBlockers; blockers.Truncated || len(blockers.Items) != 0 {
		t.Fatalf("resolved task blocker remained in coordinator context: %+v", blockers)
	}
	t.Logf("coordinator reported the current blocker for task %s version %d in workstream %s and removed it after resolution",
		selected["task_id"], blocked.Version, writer.WorkstreamID)
	selected["expected_version"] = unblocked.Version
	budget(0)
	var w store.Workspace
	output, err := exec.CommandContext(ctx, harness, "workspace", "prepare-snapshot", "--project-root", binding.Manifest.ProjectRoot,
		"--workspace-root", grant.WorkspacePrepareRoot, "--mission", grant.MissionID, "--workstream", reviewer.WorkstreamID, "--git", git,
		"--base", base, "--request-id", "steering-review", "--confirm").CombinedOutput()
	if err != nil || json.Unmarshal(output, &w) != nil {
		t.Fatalf("prepare review lane: %s, %v", output, err)
	}
	type launch struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
	}
	var reviewRun, writerRun, replay launch
	call("coordinator_launch_fresh_reviewer", map[string]any{"request_id": "peer-editor", "workspace_id": w.ID,
		"task_id": reviewer.Stages[0].TaskID, "expected_version": reviewer.Stages[0].Version}, &reviewRun)
	budget(1)
	var priority struct{ Version int }
	call("coordinator_task_set_priority", map[string]any{"task_id": selected["task_id"], "expected_version": selected["expected_version"], "priority": 10}, &priority)
	setState(core.MissionActive)
	deny(launchWriter, selected, "independently eligible")
	budget(1)
	items := plan("READY", 2)
	pick := items[0]
	if pick.TaskID != selected["task_id"] || pick.ExpectedVersion != priority.Version || pick.Priority != 10 ||
		pick.Profile != (store.AgentDefinitionRef{Name: "writing-lane", Version: 1}) || pick.WorkspaceStrategy != "ARTIFACT_DIRECTORY" ||
		pick.WorkstreamID != writer.WorkstreamID || pick.PreparedWorkspaceID != selected["workspace_id"] ||
		items[1].PreparedWorkspaceID != waiting["workspace_id"] || pick.PreparedWorkspaceID == items[1].PreparedWorkspaceID {
		t.Fatalf("context ranked a different task or lost the exact launch identity: %+v", items)
	}
	selected["expected_version"] = pick.ExpectedVersion
	selected["workspace_id"] = pick.PreparedWorkspaceID
	call(launchWriter, selected, &writerRun)
	deny(launchWriter, waiting, "provisioning attempt budget exhausted")
	plan("PROVISION_BUDGET_EXHAUSTED", 0)
	setState(core.MissionPaused)
	call(launchWriter, selected, &replay)
	if reviewRun.Turn == "" || writerRun.Turn == "" || reviewRun.Turn == writerRun.Turn ||
		replay.Turn != writerRun.Turn || replay.Reservation.ID != writerRun.Reservation.ID {
		t.Fatalf("paused team lost exact launch replay or native concurrency: %+v, %+v, %+v", reviewRun, writerRun, replay)
	}
	budget(2)
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`CREATE TRIGGER interrupt_steering_worktree_prepare BEFORE UPDATE OF state ON workspaces
		WHEN OLD.state='PROVISIONING' AND NEW.state='READY' AND OLD.strategy='GIT_WORKTREE'
		BEGIN SELECT RAISE(ABORT,'fixture lost worktree preparation finalization'); END`); err != nil {
		t.Fatal(err)
	}
	const worktreeRequest = "steering-worktree-recovery"
	const prepareWorkspace = "coordinator_workspace_prepare"
	deny(prepareWorkspace, map[string]string{"request_id": worktreeRequest, "workstream_id": reviewer.WorkstreamID},
		"fixture lost worktree preparation finalization")
	if _, err := fixture.Exec(`DROP TRIGGER interrupt_steering_worktree_prepare`); err != nil {
		t.Fatal(err)
	}
	priorGrant := grant
	old := control
	grant = replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase,
		"--allow-artifact-workspace", "--snapshot-reviewer-profile", grant.SnapshotReviewerProfile, "--max-provision-attempts", "2")
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var displaced NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, old, "coordinator_native_assignments", map[string]string{}, &displaced); err == nil {
		t.Fatal("displaced coordinator retained execution inventory")
	}
	if _, err := db.CoordinatorUnfinishedWorkspacePreparations(priorGrant); err == nil {
		t.Fatal("displaced grant retained preparation replay readback")
	}
	var pending struct {
		Preparations []store.UnfinishedWorkspacePreparation `json:"unfinished_workspace_preparations"`
	}
	call("coordinator_context", map[string]string{}, &pending)
	if len(pending.Preparations) != 1 {
		t.Fatalf("replacement did not recover the unfinished worktree: %+v", pending)
	}
	preparation := pending.Preparations[0]
	if preparation.RequestID != worktreeRequest || preparation.State != "PROVISIONING" ||
		preparation.Strategy != "GIT_WORKTREE" || preparation.Workstream != reviewer.WorkstreamID {
		t.Fatalf("replacement lost exact worktree replay arguments: %+v", preparation)
	}
	before, err := db.Workspace(grant.ProjectID, preparation.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := os.Stat(before.Directory)
	if err != nil {
		t.Fatal(err)
	}
	var recovered store.Workspace
	call(prepareWorkspace, map[string]string{"request_id": preparation.RequestID,
		"workstream_id": preparation.Workstream, "strategy": preparation.Strategy}, &recovered)
	readyIdentity, err := os.Stat(recovered.Directory)
	if err != nil || !os.SameFile(identity, readyIdentity) || recovered.ID != before.ID ||
		recovered.State != "READY" || recovered.AdminID != before.ID || recovered.BaseRevision != base {
		t.Fatalf("replay lost the original worktree or Git registration: %+v, %v", recovered, err)
	}
	pending.Preparations = nil
	call("coordinator_context", map[string]string{}, &pending)
	if len(pending.Preparations) != 0 {
		t.Fatalf("confirmed workspace remained in unfinished preparations: %+v", pending)
	}
	t.Logf("replacement grant %d recovered preparation %s on the original Git worktree %s and retained both live slots",
		grant.Version, preparation.RequestID, recovered.ID)
	var inventory NativeAssignmentInventory
	call("coordinator_native_assignments", map[string]string{}, &inventory)
	if len(inventory.Assignments) != 2 || inventory.Truncated {
		t.Fatalf("replacement lost concurrent assignment custody: %+v", inventory)
	}
	active := make(map[string]NativeAssignmentStatus)
	for _, item := range inventory.Assignments {
		active[item.ReservationID] = item
	}
	pins := map[string]store.AgentDefinitionRef{
		writerRun.Reservation.ID: {Name: "writing-lane", Version: 1},
		reviewRun.Reservation.ID: {Name: "review-lane", Version: 1},
	}
	for _, run := range []launch{reviewRun, writerRun} {
		item := active[run.Reservation.ID]
		if item.CurrentGrant || item.TurnID != run.Turn || item.TurnStatus != "inProgress" ||
			item.AssignmentID != run.Delivery["assignment_id"] || item.StartedTurnID != run.Turn || item.Execution != "OBSERVED_ACTIVE" ||
			item.Profile != pins[run.Reservation.ID] || item.ProfileStatus != "PINNED" || item.ExecutionSlot != "HELD" {
			t.Fatalf("replacement did not observe exact prior turn %s: %+v", run.Turn, item)
		}
		var recovery struct {
			Recovery string
			Turn     string `json:"started_turn_id"`
			Outbox   string `json:"outbox_id"`
		}
		call("coordinator_recover_fresh_execution", map[string]string{"reservation_id": run.Reservation.ID}, &recovery)
		if recovery.Recovery != "ALREADY_RECORDED" || recovery.Turn != run.Turn || recovery.Outbox != run.Delivery["outbox_id"] {
			t.Fatalf("replacement did not retain original typed receipt: %+v", recovery)
		}
	}
	deny(launchWriter, waiting, "team is held")
	setState(core.MissionActive)
	deny(launchWriter, waiting, "assignment capacity exhausted")
	plan("CAPACITY_EXHAUSTED", 0)
	budget(0)
	// Route drift must withhold native observation without hiding ownership.
	if _, err := fixture.Exec(`UPDATE workspace_writer_runtime_routes SET profile_path=? WHERE reservation_id=?`,
		grant.WritableCodexProfile+"-fixture-mismatch", writerRun.Reservation.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(`UPDATE workspace_native_reviewers SET socket_path=? WHERE reservation_id=?`,
		grant.NativeSocket+"-fixture-mismatch", reviewRun.Reservation.ID); err != nil {
		t.Fatal(err)
	}
	inventory = NativeAssignmentInventory{}
	call("coordinator_native_assignments", map[string]string{}, &inventory)
	if len(inventory.Assignments) != 2 {
		t.Fatalf("mismatched runtime silenced outstanding ownership: %+v", inventory)
	}
	for _, item := range inventory.Assignments {
		if item.Execution != "PRIOR_GRANT_UNOBSERVED" || item.TurnID != "" || active[item.ReservationID].AssignmentID != item.AssignmentID ||
			item.Profile != pins[item.ReservationID] || item.ProfileStatus != "PINNED" || item.ExecutionSlot != "HELD" {
			t.Fatalf("changed runtime acquired native observation authority: %+v", item)
		}
	}
	t.Logf("replacement grant %d observed concurrent writer turn %s and reviewer turn %s, preserved their receipts, and retained both pinned profiles and held slots through route mismatch",
		grant.Version, writerRun.Turn, reviewRun.Turn)
	t.Logf("coordinator context selected fresh task %s at version %d with %s v%d, ranked ahead of its peer",
		pick.TaskID, pick.ExpectedVersion, pick.Profile.Name, pick.Profile.Version)
}
