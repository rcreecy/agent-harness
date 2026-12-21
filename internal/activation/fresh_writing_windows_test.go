package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

const stableWritingAnchor = "1212121212121212121212121212121212121212121212121212121212121212"

const writingFixtureSourcePath = "sources/independent-verification.txt"
const writingFixtureSource = "Disposable source record: signed Add(13, -6) returns 7. The fixture verifies the pinned delivery path and does not run a model.\n"
const writingFixtureBrief = "Write a quick-start for Go developers using this disposable calculator. State that Add(13,-6) returns 7 and show the executable example. Cite sources/independent-verification.txt. Report the documented result and avoid broader claims about overflow or untested inputs. The editorial stages must check the example against the cited verification record"

func openStableWritingFixture(t *testing.T, ctx context.Context, harness, socket, profile string, fixture Manifest,
	db *store.Store, plan store.CoordinatorGrant,
) (store.CoordinatorGrant, CoordinatorBinding, *productiveTaskObserver) {
	t.Helper()
	if err := writeManifest(filepath.Join(fixture.StateRoot, "manifest.json"), fixture); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, harness, "coordinator", "enable", "--project-root", fixture.ProjectRoot,
		"--mission", plan.MissionID, "--expected-version", fmt.Sprint(plan.Version), "--max-concurrency", "1", "--stable-workspace", "--confirm")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stable planning grant: %v: %.500s", err, out)
	}
	initial, err := db.CoordinatorGrant(plan.ProjectID)
	if err != nil || initial.Version != plan.Version+1 || initial.AllowArtifactWorkspace {
		t.Fatalf("expected one limited stable planning grant: %v", err)
	}
	binding, err := BindCoordinator(fixture.ProjectRoot)
	if err != nil || !binding.HasStableWorkspace() {
		t.Fatalf("stable writing workspace unavailable: %v", err)
	}
	control := connectProductiveArtifactCoordinator(t, ctx, socket, profile, binding.Workspace(initial.Version), true)
	control.grantVersion = initial.Version
	var catalog productiveTaskCatalog
	if err := control.call(ctx, "mcpServerStatus/list", map[string]any{
		"threadId": control.threadID, "serverName": "agent_harness_control", "detail": "toolsAndAuthOnly", "limit": 10,
	}, &catalog); err != nil || len(catalog.Data) != 1 {
		t.Fatalf("native cached writing catalog unavailable: %v", err)
	}
	for _, name := range []string{"coordinator_workspace_prepare", "coordinator_launch_fresh_writer", "coordinator_launch_fresh_reviewer",
		"coordinator_capture_directory_deliverable", "coordinator_read_directory_deliverable", "coordinator_mission_complete"} {
		if catalog.Data[0].Tools[name] == nil {
			t.Fatalf("limited startup catalog omitted %s", name)
		}
	}
	var unused map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{
		"request_id": "undelegated-draft", "strategy": "ARTIFACT_DIRECTORY",
	}, &unused); err == nil || !strings.Contains(err.Error(), "worktree preparation is unavailable") {
		t.Fatalf("startup catalog presence bypassed the planning grant: %v", err)
	}
	return initial, binding, control
}

func adoptStableWritingGrant(t *testing.T, ctx context.Context, control *productiveTaskObserver, grant store.CoordinatorGrant) {
	t.Helper()
	request := map[string]string{"request_id": "stale-draft", "strategy": "ARTIFACT_DIRECTORY"}
	var result map[string]any
	prepare := func() error {
		return callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", request, &result)
	}
	if err := prepare(); err == nil || !strings.Contains(err.Error(), "read coordinator_context before continuing") {
		t.Fatalf("submitting through the cached catalog bypassed grant adoption: %v", err)
	}
	var context struct {
		Version   int  `json:"grant_version"`
		Delegated bool `json:"artifact_workspace_delegated"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &context); err != nil ||
		context.Version != grant.Version || !context.Delegated {
		t.Fatalf("same native thread did not adopt the writing grant: %+v, %v", context, err)
	}
	if err := prepare(); err == nil || !strings.Contains(err.Error(), "grant version is required") {
		t.Fatalf("adopted grant accepted a stale workspace request: %v", err)
	}
	control.grantVersion = context.Version
	t.Logf("same anonymous native thread adopted writing grant %d without requesting a new catalog", context.Version)
}

func checkFreshTechnicalWriting(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, base string,
) {
	t.Helper()
	root := binding.Manifest.ProjectRoot
	call := func(tool string, args any, result any) {
		t.Helper()
		if err := callProductiveCoordinator(ctx, control, tool, args, result); err != nil {
			t.Fatal(err)
		}
	}
	type progressView struct {
		Version               int `json:"mission_version"`
		store.MissionProgress `json:"mission_progress"`
	}
	readProgress := func() progressView {
		t.Helper()
		var view progressView
		call("coordinator_context", map[string]string{}, &view)
		return view
	}
	complete := func(version int) map[string]any {
		t.Helper()
		var result map[string]any
		call("coordinator_mission_complete", map[string]int{"expected_version": version}, &result)
		return result
	}
	run := func(args ...string) []byte {
		t.Helper()
		out, err := exec.CommandContext(ctx, harness, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture command %s: %s, %v", args[0], out, err)
		}
		return out
	}
	if grant.AllowWorkspaceCapture || !grant.AllowArtifactWorkspace {
		t.Fatal("writing probe requires an artifact-directory grant without Git capture")
	}
	var limit map[string]int
	call("coordinator_set_concurrency", map[string]int{"expected_version": 1, "limit": 1}, &limit)
	publish := func(name string) store.AgentDefinitionRef {
		var profile store.AgentDefinition
		example := readSpecialistExample(t, name)
		example.Runtime = core.ProfileRuntime{Provider: "openai", ReasoningEffort: "low"}
		call("coordinator_agent_publish", example, &profile)
		return profile.AgentDefinitionRef
	}
	writer := publish("technical-writer")
	editor := publish("technical-editor")
	pins := map[string]store.AgentDefinitionRef{"draft": writer, "edit": editor, "revise": writer, "validate": editor}
	var definition store.TeamDefinition
	call("coordinator_team_publish_reference", map[string]any{"name": "operator-guide", "reference": "technical-writing",
		"expected_version": 0, "reference_version": 3, "agents_by_stage": pins}, &definition)
	var team store.TeamInstance
	call("coordinator_team_instantiate", map[string]any{"request_id": "operator-guide-fixture", "name": "operator-guide", "definition_name": definition.Name,
		"definition_version": definition.Version, "objective": writingFixtureBrief}, &team)
	if limit["limit"] != 1 || len(team.Stages) != 4 {
		t.Fatalf("writing fixture did not establish four stages at capacity one: %+v, %+v", limit, team)
	}
	if result := complete(readProgress().Version); result["completion_state"] != "WORK_REMAINS" || result["dispatch"] != nil {
		t.Fatalf("closeout acted on an unfinished writing mission: %+v", result)
	}
	// The prepared run uses a separately enrolled attester without provisioning a worker.
	attester := core.NewID()
	if err := db.EnrollSessionForProjectRole(attester, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	const draft = "# Calculator\n\nRun the example and observe the sum.\n\nSource: " + writingFixtureSourcePath + "\n"
	const revision = "# Calculator\n\nCall Add(13, -6). The expected sum is 7.\n\nSource: " + writingFixtureSourcePath + "\n"
	const finding = "The example needs explicit inputs and an expected result."
	type document struct{ id, body string }
	var drafted, revised document
	var editorialReport string
	sessions := make(map[string]bool)
	for _, stage := range team.Stages {
		status, err := db.StatusForProject(stage.TaskID, grant.ProjectID)
		if err != nil || status["state"] != core.Ready {
			t.Fatalf("writing stage %s not ready: %+v, %v", stage.StageID, status, err)
		}
		version, ok := status["version"].(int)
		if !ok {
			t.Fatalf("stage %s lost its task version", stage.StageID)
		}
		isWriter := pins[stage.StageID] == writer
		var workspace store.Workspace
		tool, interrupt := "coordinator_launch_fresh_reviewer", "coordinator_interrupt_reviewer"
		if isWriter {
			tool, interrupt = "coordinator_launch_fresh_writer", "coordinator_interrupt_writer"
			call("coordinator_workspace_prepare", map[string]string{"request_id": stage.StageID, "strategy": "ARTIFACT_DIRECTORY"}, &workspace)
		} else {
			workspace = prepareWritingReviewSnapshot(t, ctx, binding.Database, control, stage.StageID, base)
			source, err := os.ReadFile(filepath.Join(workspace.Directory, writingFixtureSourcePath))
			if err != nil || string(source) != writingFixtureSource {
				t.Fatalf("stage %s lost the source dossier at its pinned base: %v", stage.StageID, err)
			}
		}
		workspaceID := workspace.ID
		if !isWriter {
			var context struct {
				FreshWork store.FreshWork `json:"fresh_work"`
			}
			call("coordinator_context", map[string]string{}, &context)
			choices := context.FreshWork.Tasks
			if context.FreshWork.State != "READY" || len(choices) != 1 || choices[0].TaskID != stage.TaskID ||
				choices[0].ExpectedVersion != version || choices[0].PreparedWorkspaceID != workspace.ID ||
				choices[0].BaseRevision != base || choices[0].CaptureSnapshot != nil {
				t.Fatalf("stage %s could not recover its prepared editorial snapshot: %+v", stage.StageID, context.FreshWork)
			}
			workspaceID = choices[0].PreparedWorkspaceID
		}
		args := map[string]any{"request_id": "write-guide-" + stage.StageID, "workspace_id": workspaceID,
			"task_id": stage.TaskID, "expected_version": version}
		var launch struct {
			Reservation store.NativeWorkerReservation
			Turn        string `json:"started_turn_id"`
			Settled     string `json:"settled_turn_id"`
			Delivery    map[string]string
			Generation  int
		}
		var recoveredReservation, recoveredOutbox, recoveredTurn string
		if stage.StageID == "edit" && os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS") == "1" {
			recoveredReservation, recoveredOutbox, recoveredTurn = loseNativeFreshAcknowledgement(t, ctx, db, grant, workspace, "write-guide-edit", stage.TaskID, version, true)
			var recovered map[string]any
			call("coordinator_recover_fresh_execution", map[string]string{"reservation_id": recoveredReservation}, &recovered)
			if recovered["recovery"] != "OBSERVED" || recovered["outbox_id"] != recoveredOutbox || recovered["started_turn_id"] != recoveredTurn {
				t.Fatalf("editor recovery did not restore its original native turn: %+v", recovered)
			}
			t.Logf("recovered editorial turn %s for outbox %s before normal fixture handoff and mission closeout", recoveredTurn, recoveredOutbox)
		}
		call(tool, args, &launch)
		session, outbox := launch.Reservation.NativeSessionID, launch.Delivery["outbox_id"]
		if recoveredTurn != "" && (launch.Reservation.ID != recoveredReservation || outbox != recoveredOutbox || launch.Turn != recoveredTurn) {
			t.Fatalf("editor launch replay changed the recovered execution: %+v", launch)
		}
		if launch.Turn == "" || launch.Reservation.State != store.NativeWorkerObserved || sessions[session] {
			t.Fatalf("stage %s did not acknowledge its own fresh turn: %+v", stage.StageID, launch)
		}
		sessions[session] = true
		assignment := core.Assignment{TaskID: stage.TaskID, ID: launch.Delivery["assignment_id"], SessionID: session, Generation: launch.Generation}
		worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = worker.conn.CloseNow() })
		worker.threadID = session
		receipt := map[string]string{"project_id": grant.ProjectID, "task_id": assignment.TaskID, "assignment_id": assignment.ID,
			"session_id": session, "generation": fmt.Sprint(assignment.Generation), "outbox_id": outbox}
		var delivery struct {
			Context store.DirectiveTaskContext `json:"task_context"`
			Turn    string                     `json:"native_turn_id"`
		}
		if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &delivery); err != nil ||
			delivery.Turn != launch.Turn || delivery.Context.AgentDefinition == nil ||
			delivery.Context.AgentDefinition.AgentDefinitionRef != pins[stage.StageID] ||
			!strings.HasPrefix(delivery.Context.Objective, writingFixtureBrief+". ") ||
			(isWriter && delivery.Context.DeliverablePath != store.DirectoryDeliverableName) ||
			(!isWriter && delivery.Context.SnapshotRevision != base) {
			t.Fatalf("stage %s lost its launch context: %+v, %v", stage.StageID, delivery, err)
		}
		readDocument := func(expected document) {
			t.Helper()
			receipt["prerequisite_deliverable_id"] = expected.id
			var shared store.SharedDirectoryDeliverable
			err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &shared)
			delete(receipt, "prerequisite_deliverable_id")
			if err != nil || shared.Base64 != base64.StdEncoding.EncodeToString([]byte(expected.body)) {
				t.Fatalf("stage %s did not receive the exact accepted document: %+v, %v", stage.StageID, shared, err)
			}
		}
		if stage.StageID != "draft" {
			readDocument(drafted)
		}
		if stage.StageID == "revise" || stage.StageID == "validate" {
			receipt["prerequisite_artifact_id"] = editorialReport
			var editorial store.SharedReviewArtifact
			if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &editorial); err != nil || editorial.Text != finding {
				t.Fatalf("stage %s lost immutable editorial findings: %+v, %v", stage.StageID, editorial, err)
			}
		}
		if stage.StageID == "validate" {
			delete(receipt, "prerequisite_artifact_id")
			readDocument(revised)
		}
		body, reportText := draft, finding
		if stage.StageID == "revise" {
			body = revision
		}
		if stage.StageID == "validate" {
			reportText = "Fixture validation. The revised example gives exact inputs and its expected sum."
		}
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		if isWriter {
			if err := os.WriteFile(filepath.Join(workspace.Directory, store.DirectoryDeliverableName), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			receipt["measure_deliverable"] = "true"
			var measurement store.DirectoryDeliverableMeasurement
			if _, hasPrerequisite := receipt["prerequisite_artifact_id"]; hasPrerequisite {
				if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &measurement); err == nil ||
					!strings.Contains(err.Error(), "cannot select a prerequisite") {
					t.Fatalf("stage %s allowed a mixed measurement and prerequisite request: %v", stage.StageID, err)
				}
				delete(receipt, "prerequisite_artifact_id")
			}
			receipt["session_id"] = grant.SessionID
			if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &measurement); err == nil {
				t.Fatalf("stage %s measured through another session's binding", stage.StageID)
			}
			receipt["session_id"] = session
			if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &measurement); err != nil ||
				measurement.SHA256 != digest || measurement.Size != len(body) {
				t.Fatalf("stage %s could not measure its exact deliverable through the worker tool: %+v, %v", stage.StageID, measurement, err)
			}
			reportText = "Fixture guide handoff.\ndeliverable-sha256: " + measurement.SHA256
			delete(receipt, "measure_deliverable")
		}
		claim, err := db.CompleteNativeHandoff(store.NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment, OutboxID: outbox,
			QueueID: launch.Turn, Payload: "Disposable fixture handoff", Kind: store.IndependentReviewGate, Outcome: "PASS", ReviewText: reportText})
		if err != nil {
			t.Fatal(err)
		}
		evidence := claim["review_artifact_id"]
		capture := map[string]any{"workspace_id": workspace.ID, "expected_version": workspace.Version, "sha256": digest}
		const captureTool = "coordinator_capture_directory_deliverable"
		var saved store.DirectoryDeliverable
		if isWriter {
			receipt["measure_deliverable"] = "true"
			var retiredMeasurement store.DirectoryDeliverableMeasurement
			if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", receipt, &retiredMeasurement); err == nil {
				t.Fatalf("stage %s retained measurement after handing off its output", stage.StageID)
			}
			delete(receipt, "measure_deliverable")
		}
		if isWriter && callProductiveCoordinator(ctx, control, captureTool, capture, &saved) == nil {
			t.Fatal("an active fresh writer's claim released capacity before exact quiescence")
		}
		stopCaptureFixtureTurn(t, ctx, grant, control, workspace, launch.Reservation.ID, session, launch.Turn, interrupt)
		if stage.StageID == "draft" {
			previousGrant, previousControl := grant, control
			budget, err := db.CoordinatorNativeWorkerProvisionBudget(grant)
			if err != nil || budget.Remaining != len(team.Stages)-1 {
				t.Fatalf("unexpected remaining writing budget: %+v, %v", budget, err)
			}
			grant, control = replaceArtifactCoordinator(t, ctx, harness, git, binding, db, grant,
				"--snapshot-reviewer-profile", grant.SnapshotReviewerProfile, "--allow-snapshot-cleanup",
				"--allow-writer-interruption", "--allow-reviewer-interruption", "--max-provision-attempts", fmt.Sprint(budget.Remaining))
			binding, err = BindCoordinator(root)
			if err != nil || grant.SessionID == previousGrant.SessionID || grant.Version <= previousGrant.Version {
				t.Fatalf("replacement did not acquire separate coordinator authority: %v", err)
			}
			if err := callProductiveCoordinator(ctx, previousControl, "coordinator_context", map[string]string{}, nil); err == nil ||
				!strings.Contains(err.Error(), "enrollment changed") {
				t.Fatalf("displaced writing coordinator was not rejected by the enrollment fence: %v", err)
			}
			var view struct {
				Pending   []store.PendingNativeReview `json:"pending_native_reviews"`
				Status    string                      `json:"pending_native_reviews_status"`
				Truncated bool                        `json:"pending_native_reviews_truncated"`
			}
			call("coordinator_context", map[string]string{}, &view)
			if view.Status != "PENDING" || view.Truncated || len(view.Pending) != 1 || view.Pending[0].TaskID != stage.TaskID ||
				view.Pending[0].EvidenceID != evidence || view.Pending[0].Outcome != "PASS" {
				t.Fatalf("replacement could not discover the pending draft claim: %+v", view)
			}
			claimRef := view.Pending[0]
			var inventory NativeAssignmentInventory
			call("coordinator_native_assignments", map[string]string{}, &inventory)
			if inventory.Truncated || len(inventory.Assignments) != 1 {
				t.Fatalf("replacement lost the exact pending assignment: %+v", inventory)
			}
			pending := inventory.Assignments[0]
			if pending.CurrentGrant || pending.TaskID != stage.TaskID || pending.ReservationID != launch.Reservation.ID ||
				pending.WorkspaceID != workspace.ID || pending.Generation != assignment.Generation || pending.StartedTurnID != launch.Turn {
				t.Fatalf("replacement read back another assignment: %+v", pending)
			}
			var recovered store.NativeReviewArtifact
			call("coordinator_review_artifact", map[string]string{"task_id": claimRef.TaskID, "evidence_id": claimRef.EvidenceID}, &recovered)
			reference := recovered.DirectoryCapture
			if recovered.EvidenceID != evidence || recovered.Version != claimRef.Version || recovered.SHA256 != claimRef.SHA256 ||
				recovered.AssignmentID != assignment.ID ||
				recovered.Generation != assignment.Generation || recovered.Text != reportText ||
				recovered.DirectoryPreservation != "CAPTURE_REQUIRED" || reference == nil || reference.WorkspaceID != workspace.ID ||
				reference.WorkspaceVersion != workspace.Version || reference.SHA256 != digest || reference.WriterReservationID != launch.Reservation.ID {
				t.Fatalf("replacement lost the pending draft claim: %+v", recovered)
			}
			capture = map[string]any{"workspace_id": reference.WorkspaceID, "expected_version": reference.WorkspaceVersion, "sha256": reference.SHA256}
			if actual, err := db.CoordinatorNativeWorkerProvisionBudget(grant); err != nil ||
				actual.Used != 0 || actual.Limit != budget.Remaining {
				t.Fatalf("replacement expanded or spent the inherited allowance: %+v, %v", actual, err)
			}
			t.Logf("replacement coordinator recovered draft turn %s and uncaptured handoff %s", launch.Turn, evidence)
		}
		if isWriter {
			call(captureTool, capture, &saved)
			if stage.StageID == "draft" {
				settlement, err := db.FreshExecutionReadback(grant, launch.Reservation)
				if err != nil || settlement["settled_turn_id"] != launch.Turn {
					t.Fatalf("replacement did not settle the original draft turn: %+v, %v", settlement, err)
				}
			} else {
				call(tool, args, &launch)
				if launch.Settled != launch.Turn {
					t.Fatalf("revision capture did not settle its exact turn: %+v", launch)
				}
			}
			if saved.EvidenceID != evidence || saved.SHA256 != digest {
				t.Fatalf("directory capture lost the exact handoff: %+v", saved)
			}
			project, err := db.ProjectSnapshot(grant.ProjectID)
			task, taskErr := db.StatusForProject(stage.TaskID, grant.ProjectID)
			if err != nil || taskErr != nil || project.AssignmentCapacity["live_assignments"] != 0 || task["state"] != core.Verifying {
				t.Fatalf("preservation did not release the slot while keeping the handoff: %+v, %+v, %v, %v",
					project.AssignmentCapacity, task, err, taskErr)
			}
		}
		report, err := db.CoordinatorNativeReviewArtifact(grant, stage.TaskID, evidence)
		if err != nil {
			t.Fatal(err)
		}
		approval := []string{"task", "approve-review", "--project-root", root, "--git", git, "--task", stage.TaskID, "--expected-version",
			fmt.Sprint(report.Version), "--evidence", evidence, "--reviewer", attester, "--revision", base,
			"--review-sha256", report.SHA256, "--submitted-artifact", "--explanation", "Independent fixture attestation", "--confirm"}
		if isWriter || stage.StageID == "edit" {
			if out, err := exec.CommandContext(ctx, harness, approval...).CombinedOutput(); err == nil ||
				!strings.Contains(string(out), "workflow approval must share its required output") {
				t.Fatalf("stage %s accepted without its required share: %s, %v", stage.StageID, out, err)
			}
		}
		if isWriter {
			approval = append(approval, "--share-deliverable-with-dependents")
		} else if stage.StageID == "edit" {
			approval = append(approval, "--share-with-dependents")
			editorialReport = evidence
		}
		run(approval...)
		if isWriter {
			var retired WorkerStatus
			call("coordinator_retire_completed_managed_writer", map[string]any{"reservation_id": launch.Reservation.ID, "cleanup_workspace": true}, &retired)
			if retired.Execution != "OBSERVED_ARCHIVED" {
				t.Fatalf("stage %s writer was not archived: %+v", stage.StageID, retired)
			}
			if _, err := os.Lstat(workspace.Directory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stage %s directory still exists: %v", stage.StageID, err)
			}
			if stage.StageID == "draft" {
				drafted = document{workspace.ID, body}
			} else {
				revised = document{workspace.ID, body}
			}
		} else {
			if snapshot, err := db.ProjectSnapshot(grant.ProjectID); err != nil || snapshot.AssignmentCapacity["live_assignments"] != 1 {
				t.Fatalf("accepted editor released its slot without durable native disposition: %+v, %v", snapshot.AssignmentCapacity, err)
			}
			var inventory NativeAssignmentInventory
			call("coordinator_native_assignments", map[string]string{}, &inventory)
			if len(inventory.Assignments) != 1 || inventory.Assignments[0].ReservationID != launch.Reservation.ID ||
				!inventory.Assignments[0].ArchiveRequired {
				t.Fatalf("accepted editor's reserved slot is missing its archive obligation: %+v", inventory)
			}
			if stage.StageID == "validate" {
				progress := readProgress()
				if progress.CompletionState != "BLOCKED" || progress.CompletionBlockers["unarchived_snapshot_reviewers"] != 1 ||
					progress.TaskStates[core.Accepted] != 4 {
					t.Fatalf("mission completion did not report the exact final archive obligation: %+v", progress)
				}
				if result := complete(progress.Version); result["completion_state"] != "BLOCKED" {
					t.Fatalf("closeout bypassed the final archive obligation: %+v", result)
				}
			}
			cleanupArgs := map[string]any{"workspace_id": workspace.ID, "expected_version": workspace.Version}
			var early map[string]any
			if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", cleanupArgs, &early); err == nil {
				t.Fatal("coordinator removed an unarchived editorial snapshot")
			}
			var retired WorkerStatus
			call("coordinator_retire_reviewer", map[string]string{"reservation_id": launch.Reservation.ID}, &retired)
			if retired.Execution != "OBSERVED_ARCHIVED" {
				t.Fatalf("stage %s editor was not archived: %+v", stage.StageID, retired)
			}
			checkWritingSnapshotCleanup(t, ctx, binding.Database, control, workspace, report, stage.StageID, launch.Turn)
			if preserved, err := db.CoordinatorNativeReviewArtifact(grant, stage.TaskID, evidence); err != nil ||
				preserved.Text != report.Text || preserved.SHA256 != report.SHA256 || preserved.AttestedRevision != base {
				t.Fatalf("retirement lost the exact attested editorial report: %+v, %v", preserved, err)
			}
		}
		t.Logf("writing stage %s used thread %s turn %s handoff %s", stage.StageID, session, launch.Turn, evidence)
	}
	if budget, err := db.CoordinatorNativeWorkerProvisionBudget(grant); err != nil || budget.Used != len(team.Stages)-1 || budget.Remaining != 0 {
		t.Fatalf("replacement did not finish within the exact remaining allowance: %+v, %v", budget, err)
	}
	progress := readProgress()
	var retainedWorkspace string
	latencies := make(map[string]int64, len(team.Stages))
	for _, item := range progress.AcceptedTasks.Items {
		if item.AdmissionToAcceptanceMs == nil {
			t.Fatalf("accepted stage %s did not retain measured elapsed time", item.ID)
		}
		latencies[item.ID] = *item.AdmissionToAcceptanceMs
		if item.ID == team.Stages[2].TaskID && item.Acceptance.Status == "RECORDED" {
			retainedWorkspace = item.DirectoryWorkspaceID
		}
	}
	if retainedWorkspace != revised.id || progress.TaskStates[core.Accepted] != 4 || progress.AcceptedTasks.Truncated || progress.CompletionState != "READY" {
		t.Fatalf("mission progress did not locate the accepted guide or confirm readiness: %+v", progress)
	}
	var stale map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_mission_complete", map[string]int{"expected_version": progress.Version + 1}, &stale); err == nil {
		t.Fatal("closeout accepted another mission version")
	}
	closeout := complete(progress.Version)
	if closeout["completion_state"] != "COMPLETED" || closeout["mission_state"] != core.MissionCompleted || closeout["dispatch"] != nil {
		t.Fatalf("coordinator did not close the ready fresh mission: %+v", closeout)
	}
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var catalog productiveTaskCatalog
	if err := control.call(ctx, "mcpServerStatus/list", map[string]any{
		"threadId": control.threadID, "serverName": "agent_harness_control", "detail": "toolsAndAuthOnly", "limit": 10,
	}, &catalog); err != nil || len(catalog.Data) != 1 || catalog.Data[0].Tools["coordinator_mission_complete"] == nil {
		t.Fatalf("replacement connection could not discover completed closeout readback: %+v, %v", catalog, err)
	}
	if replay := complete(progress.Version); replay["completion_state"] != "COMPLETED" || replay["mission_version"] != closeout["mission_version"] {
		t.Fatalf("closeout replay changed the completion version: %+v", replay)
	}
	closed := readProgress()
	if closed.CompletionState != "COMPLETED" || closed.TaskStates[core.Accepted] != 4 || len(closed.AcceptedTasks.Items) != len(latencies) {
		t.Fatalf("coordinator lost completed mission readback: %+v", closed)
	}
	for _, item := range closed.AcceptedTasks.Items {
		elapsed, measured := latencies[item.ID]
		if !measured || item.AdmissionToAcceptanceMs == nil || *item.AdmissionToAcceptanceMs != elapsed {
			t.Fatalf("reconnecting changed the measured elapsed time for %s", item.ID)
		}
	}
	for _, stage := range team.Stages {
		t.Logf("writing stage %s admission to acceptance: %d ms", stage.StageID, latencies[stage.TaskID])
	}
	var retained struct{ Base64 string }
	call("coordinator_read_directory_deliverable", map[string]string{"workspace_id": retainedWorkspace}, &retained)
	if len(sessions) != 4 || retained.Base64 != base64.StdEncoding.EncodeToString([]byte(revision)) {
		t.Fatalf("accepted guide was unavailable after directory removal: %+v", retained)
	}
	t.Logf("coordinator completed mission %s after four accepted fresh turns, final reviewer archive and retained guide from %s", grant.MissionID, revised.id)
}

func checkWritingSnapshotCleanup(t *testing.T, ctx context.Context, database string, control *productiveTaskObserver,
	workspace store.Workspace, report store.NativeReviewArtifact, stage, turn string,
) {
	t.Helper()
	const tool = "coordinator_workspace_cleanup"
	args := map[string]any{"workspace_id": workspace.ID, "expected_version": workspace.Version}
	if stage == "edit" {
		fixture, err := sql.Open("sqlite", database)
		if err != nil {
			t.Fatal(err)
		}
		defer fixture.Close()
		const archive = `UPDATE events SET payload=json_set(payload,'$.result.native_turn_id',?)
			WHERE kind='SNAPSHOT_REVIEWER_ARCHIVED' AND json_extract(payload,'$.result.workspace_id')=?`
		if _, err := fixture.Exec(archive, "other-turn", workspace.ID); err != nil {
			t.Fatal(err)
		}
		var rejected map[string]any
		if err := callProductiveCoordinator(ctx, control, tool, args, &rejected); err == nil {
			t.Fatal("coordinator removed a snapshot archived for a different turn")
		}
		if _, err := fixture.Exec(archive, turn, workspace.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.Exec(`UPDATE native_review_artifacts SET body=? WHERE evidence_id=?`, "fixture changed report", report.EvidenceID); err != nil {
			t.Fatal(err)
		}
		if err := callProductiveCoordinator(ctx, control, tool, args, &rejected); err == nil {
			t.Fatal("coordinator removed a snapshot with corrupted retained evidence")
		}
		if _, err := os.Stat(workspace.Directory); err != nil {
			t.Fatalf("rejected cleanup changed the snapshot directory: %v", err)
		}
		if _, err := fixture.Exec(`UPDATE native_review_artifacts SET body=? WHERE evidence_id=?`, report.Text, report.EvidenceID); err != nil {
			t.Fatal(err)
		}
		var first, replay map[string]any
		if err := callProductiveCoordinator(ctx, control, tool, args, &first); err != nil ||
			first["state"] != "REMOVED" || first["cleanup_attempts"] != float64(1) {
			t.Fatalf("coordinator did not remove the accepted editorial snapshot: %+v, %v", first, err)
		}
		if err := callProductiveCoordinator(ctx, control, tool, args, &replay); err != nil ||
			replay["state"] != "REMOVED" || replay["version"] != first["version"] || replay["cleanup_attempts"] != float64(1) {
			t.Fatalf("editorial snapshot cleanup replay changed the result: %+v, %v", replay, err)
		}
	} else {
		var pass struct {
			Results []struct {
				WorkspaceID string `json:"workspace_id"`
				State       string
				Attempts    int `json:"cleanup_attempts"`
			} `json:"workspaces"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_pass",
			map[string]any{"request_id": "writing-final-cleanup", "limit": 4}, &pass); err != nil ||
			len(pass.Results) != 1 || pass.Results[0].WorkspaceID != workspace.ID ||
			pass.Results[0].State != "REMOVED" || pass.Results[0].Attempts != 1 {
			t.Fatalf("bounded cleanup did not remove the final editorial snapshot: %+v, %v", pass, err)
		}
	}
	if _, err := os.Lstat(workspace.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accepted editorial snapshot directory still exists: %v", err)
	}
	t.Logf("coordinator removed archived %s snapshot %s and retained report %s", stage, workspace.ID, report.EvidenceID)
}

func prepareWritingReviewSnapshot(t *testing.T, ctx context.Context, database string, control *productiveTaskObserver, request, base string,
) store.Workspace {
	t.Helper()
	const tool = "coordinator_workspace_prepare"
	args := map[string]string{"request_id": request, "strategy": "READ_ONLY_SNAPSHOT"}
	var recovered string
	if request == "edit" {
		fixture, err := sql.Open("sqlite", database)
		if err != nil {
			t.Fatal(err)
		}
		defer fixture.Close()
		if _, err := fixture.Exec(`CREATE TRIGGER interrupt_base_snapshot BEFORE UPDATE OF state ON workspaces
			WHEN NEW.strategy='READ_ONLY_SNAPSHOT' AND NEW.state='READY'
			BEGIN SELECT RAISE(ABORT,'fixture interrupts snapshot finalization'); END`); err != nil {
			t.Fatal(err)
		}
		var first store.Workspace
		if err := callProductiveCoordinator(ctx, control, tool, args, &first); err == nil ||
			!strings.Contains(err.Error(), "fixture interrupts snapshot finalization") {
			t.Fatalf("snapshot finalization did not hit the fixture interruption: %+v, %v", first, err)
		}
		var view struct {
			Preparations []store.UnfinishedWorkspacePreparation `json:"unfinished_workspace_preparations"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
			len(view.Preparations) != 1 || view.Preparations[0].RequestID != request || view.Preparations[0].Strategy != args["strategy"] ||
			view.Preparations[0].State != "PROVISIONING" {
			t.Fatalf("snapshot preparation could not be recovered from context: %+v, %v", view, err)
		}
		recovered = view.Preparations[0].WorkspaceID
		if _, err := fixture.Exec(`DROP TRIGGER interrupt_base_snapshot`); err != nil {
			t.Fatal(err)
		}
	}
	var workspace, replay store.Workspace
	if err := callProductiveCoordinator(ctx, control, tool, args, &workspace); err != nil ||
		workspace.State != "READY" || workspace.Strategy != args["strategy"] || workspace.BaseRevision != base || workspace.AdminID == "" ||
		(recovered != "" && workspace.ID != recovered) {
		t.Fatalf("coordinator did not prepare the exact approved-base snapshot: %+v, %v", workspace, err)
	}
	if err := callProductiveCoordinator(ctx, control, tool, args, &replay); err != nil || replay != workspace {
		t.Fatalf("snapshot replay did not preserve the original workspace: %+v, %v", replay, err)
	}
	t.Logf("coordinator prepared exact snapshot %s for %s at %s", workspace.ID, request, base)
	return workspace
}
