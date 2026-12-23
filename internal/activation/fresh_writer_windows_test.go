//go:build windows

package activation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"

	"github.com/coder/websocket"
	"golang.org/x/sys/windows"
)

type specialistExample struct {
	Name            string `json:"name"`
	ExpectedVersion int    `json:"expected_version"`
	store.AgentDefinitionInput
}

func readSpecialistExample(t *testing.T, name string) specialistExample {
	t.Helper()
	data, err := os.ReadFile(os.Getenv(productiveSpecialistExamples))
	if err != nil {
		t.Fatal(err)
	}
	var examples []specialistExample
	if err := json.Unmarshal(data, &examples); err != nil {
		t.Fatal(err)
	}
	for _, example := range examples {
		if example.Name == name {
			return example
		}
	}
	t.Fatalf("specialist example %q is missing", name)
	return specialistExample{}
}

const freshOpenEnded = "open-ended"
const freshOpenEndedIntegration = "open-ended-integration"
const freshOpenEndedRepair = "open-ended-repair"

func isCaptureRepairFixture(mode string) bool {
	return mode == "repair" || mode == freshOpenEndedRepair
}

func isOpenEndedFixture(mode string) bool {
	return mode == freshOpenEnded || mode == freshOpenEndedIntegration || mode == freshOpenEndedRepair
}

const openEndedCalculatorTest = `package calculator

import "testing"

func TestAdd(t *testing.T) {
	if Add(13, -6) != 7 {
		t.Fatal("incorrect sum")
	}
}
`

func checkNativeFreshWriter(t *testing.T, ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, lab, appData string, anonymous bool,
) {
	t.Helper()
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mode := os.Getenv(freshWriterProbe)
	writerMode := os.Getenv(productiveTaskWriter)
	headlessHandoff := !anonymous && productiveHeadlessHandoff(writerMode, os.Getenv(productiveTaskApprovalTrial))
	attendedOpenEnded := !anonymous && writerMode == productiveFreshOpenEnded
	openEnded := isOpenEndedFixture(mode) || attendedOpenEnded
	attendedDelivery := !anonymous && productiveFreshDeliveryMode(writerMode)
	handoff := attendedDelivery || openEnded || mode == "handoff" || isCaptureRepairFixture(mode) || mode == "replacement-handoff" || os.Getenv(productiveTaskWriter) == productiveFreshHandoff
	if handoff {
		var limit map[string]int
		if err := callProductiveCoordinator(ctx, control, "coordinator_set_concurrency",
			map[string]int{"expected_version": 1, "limit": 1}, &limit); err != nil || limit["limit"] != 1 {
			t.Fatalf("could not set handoff lab capacity to one: %+v, %v", limit, err)
		}
	}
	engineer := readSpecialistExample(t, "implementation-engineer")
	profile, err := db.CoordinatorPublishAgentDefinition(grant, engineer.Name, engineer.ExpectedVersion, engineer.AgentDefinitionInput)
	if err != nil {
		t.Fatal(err)
	}
	const path = "calculator.go"
	content := attendedCalculatorSource
	if mode == freshOpenEndedRepair {
		content = "package calculator\n\nfunc Add(a, b int) int { return a - b }\n"
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	objective := fmt.Sprintf("Create only %s in cwd using apply_patch, with exact bytes %q. Read task_delivery_status, then use task_complete_native_handoff with kind COMMITTED_ARTIFACT and the admitted digest prefixed with sha256:. Omit receipt_digest. Do not use the shell, network, or make commits.", path, content)
	artifact := &store.TeamStageArtifact{Path: path, ExpectedSHA256: digest}
	workspaceKind := ""
	claimDigest := "sha256:" + digest
	if openEnded {
		artifact = &store.TeamStageArtifact{OpenEnded: &store.OpenEndedGitScope{
			Version: 1, BaseRevision: grant.WorkspacePrepareBase, MaxFiles: 2, MaxBytes: 4096,
			Paths:  []store.OpenEndedGitPath{{Path: path, Mode: "100644"}, {Path: "calculator_test.go", Mode: "100644"}},
			Checks: []store.OpenEndedGitCheck{{ID: "integer-sum", Requirement: "Add(13, -6) returns 7 and is covered by a repeatable test."}},
		}}
		if isOpenEndedBatchFixture(mode) || attendedOpenEnded {
			for _, file := range []string{"totals.go", "totals_test.go", "calculator-usage.md"} {
				artifact.OpenEnded.Paths = append(artifact.OpenEnded.Paths, store.OpenEndedGitPath{Path: file, Mode: "100644"})
			}
			artifact.OpenEnded.MaxFiles = len(artifact.OpenEnded.Paths)
			artifact.OpenEnded.Checks = append(artifact.OpenEnded.Checks, store.OpenEndedGitCheck{
				ID: "batch-sum", Requirement: "Sum adds signed values, returns zero for an empty slice and has a usage example.",
			})
			objective = fixtureObjective(mode)
		} else {
			objective = "Implement and test an exported Add function that sums two integers."
		}
		if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "rebound-explicit" {
			artifact.OpenEnded.Checks[len(artifact.OpenEnded.Checks)-1].Basis = "DECLARED_TARGET_CONTRACT"
			artifact.OpenEnded.IntegrationChecks = []store.OpenEndedGitCheck{{ID: "integrated-batch", Requirement: "The exact integrated calculator passes the signed addition and batch checks.", Basis: "INTEGRATED_EXECUTABLE"}}
		}
		objective += " Report the exact changes without asserting acceptance."
		workspaceKind, claimDigest = "GIT_WORKTREE", ""
	}

	missionObjective := fixtureObjective(mode)
	if attendedOpenEnded {
		missionObjective = attendedOpenEndedObjective
	} else if attendedDelivery {
		missionObjective = attendedCalculatorObjective(path, content)
	}
	var workflow store.TeamDefinition
	if mode == freshOpenEndedIntegration || attendedDelivery || reboundValidatorFixture() {
		example := readSpecialistExample(t, "code-reviewer")
		reviewer, err := db.CoordinatorPublishAgentDefinition(grant, example.Name, example.ExpectedVersion, example.AgentDefinitionInput)
		if err != nil {
			t.Fatal(err)
		}
		workflow, err = db.CoordinatorPublishReferenceTeam(grant, "fresh-team", 0, "software-development", 2, artifact,
			map[string]store.AgentDefinitionRef{"implement": profile.AgentDefinitionRef, "validate": reviewer.AgentDefinitionRef})
		if err != nil {
			t.Fatal(err)
		}
	} else {
		workflow, err = db.CoordinatorPublishTeamDefinition(grant, "fresh-team", 0, []store.TeamStage{{
			ID: "write", Objective: objective, Role: core.RoleImplementation, Gate: store.CommittedArtifactGate,
			AgentDefinition: &profile.AgentDefinitionRef, Artifact: artifact, FreshWorkspace: workspaceKind,
		}})
	}
	if err != nil {
		t.Fatal(err)
	}
	team, err := db.CoordinatorInstantiateTeam(grant, "fresh-team-instance", store.TeamInstanceInput{
		Name: "fresh-team", DefinitionName: workflow.Name, DefinitionVersion: workflow.Version, Objective: missionObjective,
	})
	if err != nil {
		t.Fatal(err)
	}
	stage := team.Stages[0]
	var workspace store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "fresh-worktree"}, &workspace); err != nil || workspace.State != "READY" {
		t.Fatalf("prepare fresh writer worktree: %+v, %v", workspace, err)
	}
	var checkClaimPolicy func(string) error
	if headlessHandoff || (anonymous && mode == "handoff" && os.Getenv(productiveHeadlessClaimPolicy) == "claim") {
		executable := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
		mcpArgs := productiveClaimMCPArgs(grant.ProjectID, binding.Database)
		checkClaimPolicy = func(directory string) error {
			return checkProductiveHeadlessClaimPolicy(ctx, control, directory, executable, mcpArgs)
		}
		if err := checkClaimPolicy(workspace.Directory); err != nil {
			t.Fatalf("headless writer worktree policy: %v", err)
		}
		t.Log("confirmed effective claim policy in the prepared writer worktree before provision")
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
		StartedTurn string `json:"started_turn_id"`
		SettledTurn string `json:"settled_turn_id"`
		Reason      string
	}
	var resumedTurn string
	if anonymous && os.Getenv(freshWriterProbe) == freshPreclaimProbe {
		resumedTurn = resumeFreshClaimFixture(t, ctx, binding.Database, db, grant, control, "coordinator_launch_fresh_writer", args)
	}
	var outcome launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &outcome); err != nil ||
		outcome.Reservation.State != store.NativeWorkerObserved ||
		(outcome.Delivery["state"] != "SUBMITTED_UNKNOWN" && outcome.Delivery["state"] != "DELIVERED") ||
		outcome.Delivery["queued_message_id"] == "" || outcome.Generation != 1 || outcome.StartedTurn == "" {
		t.Fatalf("fresh launch did not bind a native thread and queue: %+v, %v", outcome, err)
	}
	if resumedTurn != "" && outcome.StartedTurn != resumedTurn {
		t.Fatalf("readback lost the resumed writer turn: %+v", outcome)
	}
	worker := outcome.Reservation.NativeSessionID
	observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, workspace.Directory, worker)
	if err != nil || observed.State != nativecontrol.Observed || observed.Goal != nil {
		t.Fatalf("fresh thread and absent Goal not confirmed: %+v, %v", observed, err)
	}
	assignment := core.Assignment{ID: outcome.Delivery["assignment_id"], TaskID: stage.TaskID, SessionID: worker, Generation: outcome.Generation}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outcome.Delivery["outbox_id"])
	pinned, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || pinned.AgentDefinition == nil || *pinned.AgentDefinition != profile ||
		pinned.Execution == nil || pinned.Execution.WorkflowVersion != workflow.Version {
		t.Fatalf("fresh execution lost its pinned context: %+v, %v", receipt, err)
	}
	var replay launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &replay); err != nil ||
		replay.Reservation.ID != outcome.Reservation.ID || replay.Reservation.NativeSessionID != worker ||
		replay.Digest != outcome.Digest || replay.StartedTurn != outcome.StartedTurn ||
		replay.Delivery["queued_message_id"] != outcome.Delivery["queued_message_id"] {
		t.Fatalf("fresh replay changed the durable execution: %+v, %v", replay, err)
	}
	t.Logf("fresh thread %s, turn %s, outbox %s, pinned context %s, no Goal.", worker,
		outcome.StartedTurn, outcome.Delivery["outbox_id"], outcome.Digest)
	if anonymous {
		readNativeFreshTaskProfile(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, grant.ProjectID, assignment, outcome.Delivery["outbox_id"], profile)
		t.Log("Anonymous runtime evidence covers allocation and first-turn acknowledgement.")
		if mode == freshNativeRetryProbe {
			checkFreshInterruptedWriterRetry(t, ctx, binding, db, grant, control, workspace, outcome.Reservation,
				assignment, outcome.Delivery["outbox_id"], outcome.StartedTurn, pinned)
			return
		}
		if !handoff {
			return
		}
		var interrupted store.NativeInterruptAttempt
		if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_writer", map[string]string{
			"reservation_id": outcome.Reservation.ID, "turn_id": outcome.StartedTurn, "request_id": "stop-exact-anonymous-writer",
		}, &interrupted); err != nil || interrupted.State != "OBSERVED" {
			t.Fatalf("anonymous writer did not confirm the exact interruption: %+v, %v", interrupted, err)
		}
	}
	var terminalTurn string
	var approvalTerminal windows.Handle
	var closeApprovalTerminal func()
	var approvalTitle, observedRequest string
	var announcedApproval bool
	var inspectedApproval bool
	var latest nativecontrol.Inspection
	for {
		observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, workspace.Directory, worker)
		if err != nil {
			t.Fatal(err)
		}
		latest = observed
		if observed.WaitConfirmed && observed.Turn != nil {
			if observed.Thread == nil || !slices.Contains(observed.Thread.ActiveFlags, "waitingOnApproval") {
				t.Fatalf("fresh thread %s turn %s is waiting for user input", worker, observed.Turn.ID)
			}
			if observed.Turn.ID != outcome.StartedTurn {
				t.Fatal("native approval wait did not match the original fresh turn")
			}
			if headlessHandoff {
				stopOnHeadlessApproval(t, ctx, grant, workspace, worker, outcome.StartedTurn, core.RoleImplementation)
			}
			if !inspectedApproval {
				kind, err := observeFreshApproval(ctx, grant, workspace, worker, outcome.StartedTurn, core.RoleImplementation)
				if err != nil {
					if os.Getenv(productiveTaskApprovalTrial) == "direct" {
						t.Fatalf("cannot open the approval client without exact native readback: %v", err)
					}
					t.Logf("fresh writer approval request replay unconfirmed: %v", err)
				} else {
					observedRequest = kind
					t.Logf("fresh writer native approval replayed for %s on turn %s; no response sent", kind, outcome.StartedTurn)
					if kind == productiveFreshHandoffTool {
						if !attendedOpenEnded {
							checkProductiveWriterFile(t, filepath.Join(workspace.Directory, path), content)
						}
						receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outcome.Delivery["outbox_id"])
						if err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != outcome.StartedTurn {
							t.Fatalf("pending approval changed the fresh writer receipt: %+v, %v", receipt, err)
						}
						var inventory NativeAssignmentInventory
						if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil ||
							inventory.Truncated || len(inventory.Assignments) != 1 {
							t.Fatalf("could not read the exact fresh writer assignment: %+v, %v", inventory, err)
						}
						wait := inventory.Assignments[0]
						if wait.AssignmentID != assignment.ID || wait.ReservationID != outcome.Reservation.ID || wait.WorkspaceID != workspace.ID ||
							wait.NativeSessionID != worker || wait.TurnID != outcome.StartedTurn || wait.TurnStatus != "inProgress" ||
							wait.Execution != "WAITING_ON_APPROVAL" || wait.NativeInteraction != "NATIVE_CLIENT_REQUIRED" ||
							wait.DeliveryState != "SUBMITTED_UNKNOWN" {
							t.Fatalf("coordinator could not correlate the exact fresh writer approval wait: %+v", wait)
						}
						t.Log("coordinator confirmed the exact writer approval wait and unconfirmed handoff")
					}
				}
				inspectedApproval = true
			}
			if os.Getenv(productiveTaskApprovalTrial) != "direct" {
				t.Fatalf("native approval is pending on fresh thread %s turn %s", worker, observed.Turn.ID)
			}
			if observedRequest != productiveFreshHandoffTool {
				t.Fatalf("calculator trial requires the exact handoff approval; observed %q", observedRequest)
			}
			if approvalTerminal == 0 {
				approvalTitle = "Agent Harness calculator handoff " + outcome.StartedTurn[len(outcome.StartedTurn)-8:]
				terminal, closeTerminal := openDirectWorkerTerminal(t, ctx, grant.CodexExecutable, grant.NativeSocket,
					workspace.Directory, grant.WritableCodexProfile, appData, lab, worker,
					strconv.FormatInt(productiveFreshApprovalTimeout.Milliseconds(), 10), approvalTitle,
					"Review the disposable fresh writer's native request. Use the native prompt if you authorize it. Leave the chat input empty.")
				closeApprovalTerminal = sync.OnceFunc(closeTerminal)
				defer closeApprovalTerminal()
				approvalTerminal = terminal
				continue
			}
			if state, err := windows.WaitForSingleObject(approvalTerminal, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
				t.Fatal("the official terminal exited while the fresh writer's approval was pending")
			}
			if !announcedApproval && ctx.Err() == nil {
				deadline, _ := ctx.Deadline()
				if marker := freshWriterApprovalMarker(time.Now(), deadline, observed, worker, outcome.StartedTurn, approvalTitle, observedRequest); marker != "" {
					fmt.Println(marker)
					announcedApproval = true
				}
			}
		}
		if observed.State == nativecontrol.Observed && observed.Turn != nil && observed.Turn.Status != "inProgress" {
			t.Logf("observed native thread %s turn %s: %s", worker, observed.Turn.ID, observed.Turn.Status)
			if (!anonymous && observed.Turn.Status != "completed") || (anonymous && observed.Turn.Status != "interrupted") {
				t.Fatalf("fresh writer recorded an unexpected terminal status %s", observed.Turn.Status)
			}
			if observed.Turn.ID != outcome.StartedTurn {
				t.Fatalf("observed terminal turn %s differs from the recorded launch %s", observed.Turn.ID, outcome.StartedTurn)
			}
			terminalTurn = observed.Turn.ID
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("fresh writer terminal turn observation timed out: state %s, reason %s, unavailable %t", latest.State, latest.Reason, latest.TurnUnavailable)
		case <-time.After(250 * time.Millisecond):
		}
	}
	if closeApprovalTerminal != nil {
		// The disposable client runs from the writer worktree. Release its
		// current directory before protected retirement attempts Windows cleanup.
		closeApprovalTerminal()
	}
	if mode == "replacement-handoff" {
		rewindFreshReceiptFixture(t, binding.Database, outcome.Reservation.ID, outcome.Delivery["outbox_id"], terminalTurn)
		previous := control
		grant = replaceManagedCoordinatorFixture(t, ctx, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), grant.ArtifactGitExecutable,
			binding, grant, grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase, "--allow-workspace-capture",
			"--snapshot-reviewer-profile", grant.SnapshotReviewerProfile)
		control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
		graphArgs := map[string]string{"task_id": assignment.TaskID}
		const graphTool = "coordinator_task_neighborhood"
		var graph store.TaskNeighborhood
		if err := callProductiveCoordinator(ctx, previous, graphTool, graphArgs, &graph); err == nil {
			t.Fatal("displaced coordinator could still read the graph")
		}
		readGraph := func() {
			t.Helper()
			if err := callProductiveCoordinator(ctx, control, graphTool, graphArgs, &graph); err != nil ||
				graph.Anchor != "task:"+assignment.TaskID || graph.NativeActivity != "not_observed" || graph.Truncated {
				t.Fatalf("replacement could not read the durable task neighborhood: %+v, %v", graph, err)
			}
			var owns, pinned bool
			for _, edge := range graph.Edges {
				owns = owns || (edge.Relation == "EXECUTES" && edge.From == "assignment:"+assignment.ID && edge.To == graph.Anchor)
				pinned = pinned || (edge.Relation == "PINS" && edge.From == graph.Anchor && edge.To == fmt.Sprintf("profile:%s@%d", profile.Name, profile.Version))
				if edge.Relation == "ACCEPTED_WITH" {
					t.Fatal("graph advanced the writer's acceptance gate")
				}
			}
			if !owns || !pinned {
				t.Fatalf("replacement graph lost its assignment or profile pin: %+v", graph)
			}
		}
		outbox := outcome.Delivery["outbox_id"]
		readGraph()
		if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox); err != nil ||
			receipt["state"] != "UNKNOWN" || receipt["queued_message_id"] != "" {
			t.Fatalf("graph read changed the uncertain directive: %+v, %v", receipt, err)
		}
		confirmNativeFreshReceiptRecovery(t, ctx, previous, control, grant.Version, outcome.Reservation.ID, outbox, terminalTurn)
		readGraph()
		if receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox); err != nil ||
			receipt["queued_message_id"] != terminalTurn || receipt["receipt_kind"] != "native_turn" {
			t.Fatalf("graph read after recovery lost the exact native receipt: %+v, %v", receipt, err)
		}
		t.Logf("graph read kept task %s assignment %s pinned before and after normal recovery of outbox %s",
			assignment.TaskID, assignment.ID, outbox)
	}
	if anonymous {
		// The anonymous model cannot produce work. Supply exact bytes only after
		// observing the original terminal turn, and record a fixture claim.
		if err := os.WriteFile(filepath.Join(workspace.Directory, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if openEnded {
			if err := os.WriteFile(filepath.Join(workspace.Directory, "calculator_test.go"), []byte(openEndedCalculatorTest), 0600); err != nil {
				t.Fatal(err)
			}

			if isOpenEndedBatchFixture(mode) {
				writeOpenEndedBatchFixture(t, workspace.Directory)
			}
		}
		if openEnded {
			claim := submitOpenEndedFixtureHandoff(t, ctx, grant, assignment, outcome.Delivery["outbox_id"], outcome.StartedTurn)
			if mode == freshOpenEndedRepair {
				checkOpenEndedFixtureWrongClaim(t, ctx, binding, db, grant, control, workspace, assignment, claim["evidence_id"])
			}
		} else if claim, err := db.CompleteNativeHandoff(store.NativeHandoff{
			ProjectID: grant.ProjectID, Assignment: assignment, OutboxID: outcome.Delivery["outbox_id"], QueueID: outcome.StartedTurn,
			Payload: "Fixture bytes after the exact anonymous writer was interrupted. No model output or approval.",
			Kind:    store.CommittedArtifactGate, Outcome: "UNKNOWN", Digest: claimDigest,
		}); err != nil || claim["assurance"] != "CLAIM" {
			t.Fatalf("anonymous fixture produced no bounded handoff claim: %+v, %v", claim, err)
		}
	}
	if !attendedOpenEnded {
		checkProductiveWriterFile(t, filepath.Join(workspace.Directory, path), content)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, stage.TaskID)
	if err != nil {
		t.Fatalf("fresh output lacks its native handoff: %v", err)
	}
	if openEnded {
		if _, err := db.ReserveWorkspaceCandidate(workspace, workspace.BaseRevision); err == nil {
			t.Fatal("generic preservation bypassed the open-ended capture gate")
		}
		if candidate, found, err := db.WorkspaceCandidate(workspace); err != nil || found {
			t.Fatalf("rejected generic preservation left a candidate: %+v, %v", candidate, err)
		}
	}
	var capture store.WorkspaceArtifactCapture
	captureArgs := map[string]any{
		"workspace_id": workspace.ID, "task_id": stage.TaskID, "expected_version": target.Version,
	}
	if mode == "replacement-handoff" {
		checkPriorFreshCaptureRecovery(t, ctx, db, binding, grant, control, workspace, outcome.Reservation.ID, captureArgs)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", captureArgs, &capture); err != nil ||
		capture.State != "PRESERVED" || (!openEnded && capture.SHA256 != digest) || capture.AssignmentID != assignment.ID {
		t.Fatalf("could not preserve observed fresh output: %+v, %v", capture, err)
	}
	if openEnded {
		var found bool
		capture, found, err = db.WorkspaceArtifactCapture(workspace)
		if err != nil || !found {
			t.Fatalf("read back open-ended capture: %+v, %v", capture, err)
		}
		measurement, err := capture.OpenEndedMeasurement()
		firstSource := slices.ContainsFunc(measurement.Files, func(file store.OpenEndedGitMeasuredFile) bool {
			return file.Path == path && (attendedOpenEnded || file.SHA256 == digest)
		})
		if err != nil || len(measurement.Files) != len(artifact.OpenEnded.Paths) || !firstSource {
			t.Fatalf("read back independently measured files: %+v, %v", measurement, err)
		}
		checkFreshCaptureReadback(t, ctx, control, captureArgs, "PRESERVED", capture.Revision)
	}

	t.Logf("preserved exact fresh handoff %s at %s. Independent acceptance remains a separate gate.", capture.AssignmentID, capture.Revision)
	if mode == "replacement-handoff" {
		checkFreshCaptureReadback(t, ctx, control, captureArgs, "PRESERVED", capture.Revision)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &replay); err != nil || replay.SettledTurn != terminalTurn {
		t.Fatalf("capture did not settle the exact fresh execution: %+v, %v", replay, err)
	}
	if handoff {
		review := checkFreshCapturedReview(t, ctx, db, grant, control, worker, capture, content, "fresh-capture-review", anonymous,
			anonymous && mode != "replacement-handoff" && (!openEnded || mode == freshOpenEndedRepair), checkClaimPolicy)
		if headlessHandoff {
			report := settleProductiveCaptureReview(t, ctx, db, grant, control, capture, review, lab, appData)
			current, err := db.CoordinatorNativeReviewArtifact(grant, review.Assignment.TaskID, report.EvidenceID)
			if err != nil || current.DecisionState != "AWAITING_OPERATOR_ATTESTATION" || current.SHA256 != report.SHA256 ||
				current.SnapshotRevision != capture.Revision {
				t.Fatalf("headless review did not preserve its exact report with protected acceptance pending: %s, %v", current.DecisionState, err)
			}
			writer, err := db.CommittedArtifactTarget(grant.ProjectID, capture.TaskID)
			if err != nil || writer.Version != capture.TaskVersion || writer.Assignment.ID != capture.AssignmentID {
				t.Fatalf("headless review changed the exact writer handoff before protected acceptance: %v", err)
			}
			t.Logf("headless writer and reviewer handoffs settled at %s with zero approval clients; protected acceptance awaits a separate decision", capture.Revision)
			return
		}
		if !anonymous && productiveDirectFreshWriter(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial)) {
			report := settleProductiveCaptureReview(t, ctx, db, grant, control, capture, review, lab, appData)
			if attendedOpenEnded {
				finishAttendedOpenEndedDelivery(t, ctx, binding, db, grant, control, capture, review, report, team.Stages[1].TaskID, lab, appData)
			} else if attendedDelivery {
				finishAttendedDelivery(t, ctx, binding, db, grant, control, capture, review, report, team.Stages[1].TaskID, lab, appData)
			}
		}
		if anonymous && openEnded && mode != freshOpenEndedRepair {
			checkOpenEndedFixtureAcceptance(t, ctx, binding, db, grant, control, capture, review)
		}
		if mode == freshOpenEndedIntegration {
			checkOpenEndedFixtureIntegration(t, ctx, binding, db, grant, control, capture, review, team.Stages[1].TaskID)
		}
	}
}

const productiveFreshHandoffTool = "task_complete_native_handoff"

func freshWriterApprovalMarker(at, deadline time.Time, seen nativecontrol.Inspection, thread, turn, title, request string) string {
	return freshHandoffApprovalMarker("HARNESS_FRESH_WRITER_APPROVAL_WAIT", at, deadline, seen, thread, turn, title, request)
}

func freshHandoffApprovalMarker(label string, at, deadline time.Time, seen nativecontrol.Inspection, thread, turn, title, request string) string {
	if !at.Before(deadline) || request != productiveFreshHandoffTool ||
		seen.State != nativecontrol.Observed || !seen.WaitConfirmed || seen.TurnUnavailable ||
		seen.Thread == nil || !slices.Contains(seen.Thread.ActiveFlags, "waitingOnApproval") ||
		seen.Turn == nil || seen.Turn.ID != turn || seen.Turn.Status != "inProgress" {
		return ""
	}
	return fmt.Sprintf("%s thread=%s turn=%s title=%q previously_observed_request=%q expires_at=%s",
		label, thread, turn, title, request, deadline.UTC().Format(time.RFC3339Nano))
}

func TestFreshWriterApprovalMarkerRequiresExactLiveHandoff(t *testing.T) {
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	const thread, turn, title = "fixture-thread", "fixture-turn", "fixture title"
	observed := nativecontrol.Inspection{
		State: nativecontrol.Observed, WaitConfirmed: true,
		Thread: &nativecontrol.ThreadState{ActiveFlags: []string{"waitingOnApproval"}},
		Turn:   &nativecontrol.TurnState{ID: turn, Status: "inProgress"},
	}
	marker := freshWriterApprovalMarker(at, at.Add(time.Minute), observed, thread, turn, title, productiveFreshHandoffTool)
	for _, want := range []string{"HARNESS_FRESH_WRITER_APPROVAL_WAIT", "thread=fixture-thread", "turn=fixture-turn",
		"title=\"fixture title\"", "previously_observed_request=\"task_complete_native_handoff\"", "expires_at=2026-01-01T10:01:00Z"} {
		if !strings.Contains(marker, want) {
			t.Fatalf("readiness marker omitted %q: %s", want, marker)
		}
	}
	if freshWriterApprovalMarker(at, at, observed, thread, turn, title, productiveFreshHandoffTool) != "" ||
		freshWriterApprovalMarker(at, at.Add(time.Minute), observed, thread, "other-turn", title, productiveFreshHandoffTool) != "" ||
		freshWriterApprovalMarker(at, at.Add(time.Minute), observed, thread, turn, title, "command execution") != "" {
		t.Fatal("expired or unrelated handoff emitted readiness")
	}
	for _, flags := range [][]string{nil, {"waitingOnUserInput"}} {
		observed.Thread = &nativecontrol.ThreadState{ActiveFlags: flags}
		if freshWriterApprovalMarker(at, at.Add(time.Minute), observed, thread, turn, title, productiveFreshHandoffTool) != "" {
			t.Fatal("nonapproval wait emitted readiness")
		}
	}
}

func stopOnHeadlessApproval(t *testing.T, ctx context.Context, grant store.CoordinatorGrant, workspace store.Workspace, thread, turn, role string) {
	t.Helper()
	kind, err := observeFreshApproval(ctx, grant, workspace, thread, turn, role)
	if err != nil {
		t.Fatalf("headless %s stopped on a confirmed native approval wait on turn %s. Request kind unconfirmed: %v", role, turn, err)
	}
	t.Fatalf("headless %s stopped on native approval for %q on turn %s. No approval response was sent.", role, kind, turn)
}

func observeFreshApproval(ctx context.Context, grant store.CoordinatorGrant, workspace store.Workspace, thread, turn, role string) (string, error) {
	profile, sandbox := grant.WritableCodexProfile, "workspaceWrite"
	if role == core.RoleReviewer {
		profile, sandbox = grant.SnapshotReviewerProfile, "readOnly"
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	observer, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, profile, false)
	if err != nil {
		return "", err
	}
	defer observer.conn.CloseNow()
	observer.threadID, observer.turnID = thread, turn
	observer.classifyApprovalBoundary = true

	var resumed struct {
		Thread                            productiveTaskThread
		ApprovalPolicy, ApprovalsReviewer string
		Sandbox                           struct {
			Type                                 string
			NetworkAccess                        *bool
			WritableRoots                        []string
			ExcludeTmpdirEnvVar, ExcludeSlashTmp bool
		}
	}
	var request productiveTaskRPCFrame
	for ready := false; !ready || request.Method == ""; {
		var frame productiveTaskRPCFrame
		if ready || request.Method != "" {
			frame, err = observer.receive(ctx)
		} else {
			frame, err = observer.requestFrame(ctx, "thread/resume", map[string]any{"threadId": thread, "excludeTurns": true})
		}
		if errors.Is(err, errProductiveNativeApproval) && request.Method == "" {
			request = frame
			continue
		}
		if err != nil {
			return "", err
		}
		if frame.Method != "" {
			continue
		}
		if ready || string(frame.ID) != strconv.Itoa(observer.request) ||
			frame.Error != nil || json.Unmarshal(frame.Result, &resumed) != nil ||
			resumed.Thread.ID != thread || !samePath(resumed.Thread.CWD, workspace.Directory) ||
			resumed.Thread.Status.Type != "active" || resumed.Thread.Ephemeral == nil || *resumed.Thread.Ephemeral ||
			resumed.ApprovalPolicy != "on-request" || resumed.ApprovalsReviewer != "user" ||
			resumed.Sandbox.Type != sandbox || (resumed.Sandbox.NetworkAccess != nil && *resumed.Sandbox.NetworkAccess) {
			return "", errors.New("resume did not confirm the unchanged active worker route and native policy")
		}
		if role == core.RoleImplementation && (resumed.Sandbox.NetworkAccess == nil || *resumed.Sandbox.NetworkAccess ||
			resumed.Sandbox.WritableRoots == nil || !resumed.Sandbox.ExcludeTmpdirEnvVar || !resumed.Sandbox.ExcludeSlashTmp) {
			return "", errors.New("resume did not confirm the writer's constrained workspace")
		}
		for _, root := range resumed.Sandbox.WritableRoots {
			if role == core.RoleReviewer || !samePath(root, workspace.Directory) || requireDirectCoordinatorPath(root) != nil {
				return "", errors.New("resumed writer reported a writable root outside its workspace")
			}
		}
		ready = true
	}
	return classifyFreshApproval(observer, request)
}

func classifyFreshApproval(observer *productiveTaskObserver, request productiveTaskRPCFrame) (string, error) {
	if request.Method == "mcpServer/elicitation/request" {
		_, tool, err := observer.productiveApprovalRequest(request)
		return tool, err
	}
	var target struct{ ThreadID, TurnID string }
	if json.Unmarshal(request.Params, &target) != nil || target.ThreadID != observer.threadID || target.TurnID != observer.turnID {
		return "", errors.New("native approval request did not match the fresh worker's exact turn")
	}
	switch request.Method {
	case "item/fileChange/requestApproval":
		return "file change", nil
	case "item/commandExecution/requestApproval":
		return "command execution", nil
	case "item/permissions/requestApproval":
		return "permissions", nil
	default:
		return "", errors.New("native approval request kind was unclassified")
	}
}

func TestFreshApprovalClassifiesExactRequest(t *testing.T) {
	t.Setenv(productiveTaskWriter, productiveFreshHandoff)
	const turn = "55555555-5555-4555-8555-555555555555"
	observer := &productiveTaskObserver{threadID: "fixture-thread", turnID: turn}
	for _, tc := range []struct {
		name, method, params, kind string
	}{
		{"worker claim", "mcpServer/elicitation/request", `{"threadId":"fixture-thread","turnId":"` + turn + `","serverName":"agent_harness","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":"task_complete_native_handoff"}}`, productiveFreshHandoffTool},
		{"native command", "item/commandExecution/requestApproval", `{"threadId":"fixture-thread","turnId":"` + turn + `"}`, "command execution"},
		{"stale command", "item/commandExecution/requestApproval", `{"threadId":"fixture-thread","turnId":"old-turn"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, err := classifyFreshApproval(observer, productiveTaskRPCFrame{Method: tc.method, Params: json.RawMessage(tc.params)})
			if kind != tc.kind || (err != nil) != (tc.kind == "") {
				t.Fatalf("unexpected approval classification %q, %v", kind, err)
			}
		})
	}
}

func TestSignedInTransportApprovalCatalog(t *testing.T) {
	t.Setenv(productiveTaskPreflight, signedInTransportRecovery)
	t.Setenv(productiveTaskRecovery, "workspace-writers")
	t.Setenv(productiveTaskWriter, "")
	const turn = "55555555-5555-4555-8555-555555555555"
	observer := &productiveTaskObserver{threadID: "fixture-thread", turnID: turn}
	for _, tool := range []string{"task_delivery_status", productiveFreshHandoffTool, "evidence_submit", "unrelated"} {
		args := fmt.Sprintf(`{"threadId":"fixture-thread","turnId":%q,"serverName":"agent_harness","mode":"form","_meta":{"codex_approval_kind":"mcp_tool_call","tool_name":%q}}`, turn, tool)
		got, err := classifyFreshApproval(observer, productiveTaskRPCFrame{Method: "mcpServer/elicitation/request", Params: json.RawMessage(args)})
		want := tool == "task_delivery_status" || tool == productiveFreshHandoffTool
		if (err == nil) != want || (want && got != tool) {
			t.Fatalf("transport approval catalog %s: %q %v", tool, got, err)
		}
	}
}

type captureReviewRun struct {
	Workspace     store.Workspace
	Assignment    core.Assignment
	ReservationID string
	OutboxID      string
	TurnID        string
}

func checkFreshCapturedReview(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver,
	writer string, capture store.WorkspaceArtifactCapture, content, request string, anonymous, failedFixture bool, checkClaimPolicy func(string) error,
) captureReviewRun {
	t.Helper()
	var profile store.AgentDefinition
	reviewer := readSpecialistExample(t, "code-reviewer")
	if err := callProductiveCoordinator(ctx, control, "coordinator_agent_publish", reviewer, &profile); err != nil || profile.Name != reviewer.Name {
		t.Fatalf("could not publish the independent reviewer: %+v, %v", profile, err)
	}
	var task struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	objective := "Independently review the exact preserved candidate and report exact-revision findings."
	if os.Getenv(productiveTaskWriter) == productiveFreshOpenEnded {
		objective = attendedOpenEndedReviewObjective
	} else if mode := os.Getenv(productiveTaskWriter); mode == productiveFreshDelivery || mode == productiveFreshHandoff {
		objective = attendedCalculatorReviewObjective
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]any{
		"request_id": request + "-task", "objective": objective,
		"role": core.RoleReviewer, "required_gate": store.IndependentReviewGate, "agent_definition": profile.AgentDefinitionRef,
	}, &task); err != nil || task.ID == "" {
		t.Fatalf("could not admit the pinned capture review: %+v, %v", task, err)
	}
	var snapshot store.Workspace
	snapshotArgs := map[string]string{
		"request_id": request + "-snapshot", "source_workspace_id": capture.WorkspaceID, "review_task_id": task.ID,
	}
	var recovered store.Workspace
	if os.Getenv(freshWriterProbe) == "replacement-handoff" {
		grant, control, recovered = recoverFreshReviewSnapshot(t, ctx, db, grant, control, capture, task.Version, snapshotArgs)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_prepare_capture_snapshot", snapshotArgs, &snapshot); err != nil ||
		snapshot.BaseRevision != capture.Revision || snapshot.State != "READY" ||
		(recovered.ID != "" && (snapshot.ID != recovered.ID || snapshot.AdminID != recovered.AdminID)) {
		t.Fatalf("could not prepare the exact capture snapshot: %+v, %v", snapshot, err)
	}
	if checkClaimPolicy != nil {
		if err := checkClaimPolicy(snapshot.Directory); err != nil {
			t.Fatalf("headless reviewer snapshot policy: %v", err)
		}
		t.Log("confirmed effective claim policy in the prepared reviewer snapshot before provision")
	}
	if capture.ScopeJSON != "" && anonymous {
		checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, "calculator.go"), content)
		checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, "calculator_test.go"), openEndedCalculatorTest)
	} else if capture.ScopeJSON == "" {
		checkProductiveWriterFile(t, filepath.Join(snapshot.Directory, capture.Path), content)
	}
	if mode := os.Getenv(freshWriterProbe); mode == "handoff" || mode == "replacement-handoff" {
		var view struct {
			Work store.FreshWork `json:"fresh_work"`
		}
		want := store.FreshWorkSnapshot{WorkspaceID: snapshot.ID, SourceWorkspaceID: capture.WorkspaceID, Revision: capture.Revision, State: "READY"}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
			view.Work.State != "READY" || len(view.Work.Tasks) != 1 || view.Work.Tasks[0].TaskID != task.ID ||
			view.Work.Tasks[0].ExpectedVersion != task.Version || view.Work.Tasks[0].CaptureSnapshot == nil ||
			*view.Work.Tasks[0].CaptureSnapshot != want {
			t.Fatalf("next fresh work lost the exact review snapshot: %+v, %v", view.Work, err)
		}
		t.Logf("coordinator context selected review task %s and its exact preserved snapshot %s at %s", task.ID, snapshot.ID, capture.Revision)
	}
	var review struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		StartedTurn string `json:"started_turn_id"`
		Generation  int
	}
	if request == "repaired-capture-review" {
		var legacy store.NativeWorkerReservation
		if err := callProductiveCoordinator(ctx, control, "coordinator_provision_snapshot_reviewer", map[string]any{
			"request_id": "legacy-repair-review", "workspace_id": snapshot.ID, "task_id": task.ID, "expected_version": task.Version,
		}, &legacy); err == nil {
			t.Fatalf("legacy reviewer provisioned against a repaired capture: %+v", legacy)
		}
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", map[string]any{
		"request_id": "launch-" + request, "workspace_id": snapshot.ID, "task_id": task.ID, "expected_version": task.Version,
	}, &review); err != nil || review.Reservation.State != store.NativeWorkerObserved ||
		review.Reservation.NativeSessionID == writer || review.StartedTurn == "" {
		t.Fatalf("one-slot handoff did not launch a distinct fresh reviewer: %+v, %v", review, err)
	}
	assignment := core.Assignment{ID: review.Delivery["assignment_id"], TaskID: task.ID,
		SessionID: review.Reservation.NativeSessionID, Generation: review.Generation}
	status, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, review.Delivery["outbox_id"])
	context, ok := status["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || context.AgentDefinition == nil || *context.AgentDefinition != profile || context.SnapshotRevision != capture.Revision ||
		context.SnapshotCapture == nil || context.SnapshotCapture.SourceTaskID != capture.TaskID ||
		context.SnapshotCapture.SHA256 != capture.SHA256 || context.SnapshotCapture.Path != capture.Path ||
		context.SnapshotCapture.OpenEndedScope != capture.ScopeJSON || context.SnapshotCapture.OpenEndedMeasurement != capture.MeasurementJSON {
		t.Fatalf("fresh reviewer did not get the exact capture binding: %+v, %v", status, err)
	}
	var acceptance map[string]any
	if err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
		"task_id": capture.TaskID, "expected_version": capture.TaskVersion, "revision": capture.Revision,
	}, &acceptance); err == nil {
		t.Fatal("writer was accepted while the bound independent review remained outstanding")
	}
	source, err := db.CommittedArtifactTarget(grant.ProjectID, capture.TaskID)
	if err != nil || source.Assignment.ID != capture.AssignmentID || source.Assignment.Generation != capture.Generation ||
		source.Version != capture.TaskVersion || source.Assignment.SessionID != writer {
		t.Fatalf("the new reviewer displaced the preserved writer handoff: %+v, %v", source, err)
	}
	if anonymous {
		readNativeFreshTaskProfile(t, ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, grant.ProjectID, assignment, review.Delivery["outbox_id"], profile)
		worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, true)
		if err != nil {
			t.Fatal(err)
		}
		defer worker.conn.CloseNow()
		worker.threadID = assignment.SessionID
		path := capture.Path
		if capture.ScopeJSON != "" {
			path = "calculator.go"
		}
		args := map[string]string{"project_id": grant.ProjectID, "task_id": assignment.TaskID, "assignment_id": assignment.ID,
			"session_id": assignment.SessionID, "generation": fmt.Sprint(assignment.Generation), "outbox_id": review.Delivery["outbox_id"], "review_capture_path": path}
		var file store.ReviewCaptureFile
		if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", args, &file); err != nil {
			t.Fatalf("fresh reviewer could not read the exact capture without shell: %v", err)
		}
		body, err := base64.StdEncoding.DecodeString(file.Base64)
		if err != nil || string(body) != content || file.Text != content || file.SourceTaskID != capture.TaskID || file.Revision != capture.Revision || file.Path != path ||
			file.SHA256 != fmt.Sprintf("%x", sha256.Sum256(body)) || file.ReadSource != "PRESERVED_GIT_CAPTURE" {
			t.Fatalf("review capture read returned incorrect identity or bytes: %+v %v", file, err)
		}
		args["review_capture_path"] = "unrelated.go"
		if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", args, &file); err == nil {
			t.Fatal("review capture read exposed an unpinned path")
		}
		args["review_capture_path"], args["outbox_id"] = path, core.NewID()
		if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", args, &file); err == nil {
			t.Fatal("review capture read accepted unrelated outbox")
		}
		args["outbox_id"], args["prerequisite_git_evidence_id"] = review.Delivery["outbox_id"], core.NewID()
		if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", args, &file); err == nil {
			t.Fatal("review capture read accepted mixed selectors")
		}
		t.Log("fresh reviewer read bounded exact captured Git bytes without shell; other path, outbox and mixed selectors denied")
	}
	if failedFixture {
		checkFailedCaptureReviewReadback(t, ctx, db, grant, control, assignment, review.Reservation.ID,
			review.Delivery["outbox_id"], review.StartedTurn, capture, snapshot.Directory)
	}
	if anonymous && os.Getenv(freshWriterProbe) == "replacement-handoff" {
		checkPassedCaptureReviewSettlement(t, ctx, db, grant, control, capture, captureReviewRun{Workspace: snapshot,
			Assignment: assignment, ReservationID: review.Reservation.ID, OutboxID: review.Delivery["outbox_id"], TurnID: review.StartedTurn})
	}
	t.Logf("capacity one handed off writer %s to fresh reviewer %s, turn %s, capture %s, sha256 %s",
		writer, review.Reservation.NativeSessionID, review.StartedTurn, capture.Revision, capture.SHA256)
	return captureReviewRun{Workspace: snapshot, Assignment: assignment, ReservationID: review.Reservation.ID,
		OutboxID: review.Delivery["outbox_id"], TurnID: review.StartedTurn}
}

func checkPassedCaptureReviewSettlement(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun,
) {
	t.Helper()
	claim, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: review.Assignment, OutboxID: review.OutboxID, QueueID: review.TurnID,
		Payload: "Fixture PASS handoff bound to the preserved calculator", Kind: store.IndependentReviewGate,
		Outcome: "PASS", ReviewText: "The exact calculator fixture returns the sum of its two inputs.",
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CoordinatorNativeReviewArtifact(grant, review.Assignment.TaskID, claim["review_artifact_id"])
	if err != nil || report.ClaimOutcome != "PASS" || report.DecisionState != "AWAITING_OPERATOR_ATTESTATION" || report.SnapshotRevision != capture.Revision {
		t.Fatalf("could not discover the exact pending PASS report: %+v, %v", report, err)
	}
	const settleTool = "coordinator_settle_capture_review"
	args := map[string]string{"reservation_id": review.ReservationID, "evidence_id": report.EvidenceID}
	var settlement map[string]string
	if err := callProductiveCoordinator(ctx, control, settleTool, args, &settlement); err == nil {
		t.Fatal("PASS settlement released an active reviewer")
	}
	stopCaptureFixtureTurn(t, ctx, grant, control, review.Workspace, review.ReservationID,
		review.Assignment.SessionID, review.TurnID, "coordinator_interrupt_reviewer")
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_failed_capture_review", args, &settlement); err == nil {
		t.Fatal("failed review endpoint settled a PASS report")
	}
	for _, want := range []string{"OBSERVED", "ALREADY_RECORDED"} {
		if err := callProductiveCoordinator(ctx, control, settleTool, args, &settlement); err != nil ||
			settlement["settlement"] != want || settlement["settled_turn_id"] != review.TurnID {
			t.Fatalf("PASS settlement or replay lost the exact turn: %+v, %v", settlement, err)
		}
	}
	peer := prepareFreshFixturePeer(t, ctx, control, "pending-pass-peer", capture)
	var launch struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", peer, &launch); err != nil ||
		launch.Reservation.State != store.NativeWorkerObserved || launch.Turn == "" {
		t.Fatalf("PASS settlement did not release capacity for an independent task: %+v, %v", launch, err)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, capture.TaskID)
	if err != nil || target.Assignment.ID != capture.AssignmentID || target.Version != capture.TaskVersion {
		t.Fatalf("PASS settlement lost the writer's exact handoff: %+v, %v", target, err)
	}
	fixtureFile, err := os.Stat(filepath.Join(review.Workspace.Directory, capture.Path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorAcceptCommittedArtifact(grant, target, store.CommittedArtifactObservation{
		Path: capture.Path, Revision: capture.Revision, SHA256: capture.SHA256, Size: fixtureFile.Size(),
	}, func() error {
		t.Fatal("unattested capture reached final Git confirmation")
		return nil
	}); err == nil || err.Error() != "captured artifact is awaiting its independent review acceptance" {
		t.Fatalf("PASS settlement bypassed or failed to exercise protected review attestation: %v", err)
	}
	retained, err := db.CoordinatorNativeReviewArtifact(grant, report.TaskID, report.EvidenceID)
	if err != nil || retained.DecisionState != "AWAITING_OPERATOR_ATTESTATION" || retained.SHA256 != report.SHA256 {
		t.Fatalf("PASS settlement changed its protected review obligation: %+v, %v", retained, err)
	}
	t.Logf("capacity one settled PASS review turn %s and launched peer turn %s while report %s still awaited attestation",
		review.TurnID, launch.Turn, report.EvidenceID)
}

func recoverFreshReviewSnapshot(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, version int, args map[string]string,
) (store.CoordinatorGrant, *productiveTaskObserver, store.Workspace) {
	t.Helper()
	// Stop after the same durable reservation the prepare tool records before
	// creating files. Replacement must resume it using only context readback.
	reserved, err := db.CoordinatorReserveCaptureSnapshot(grant, args["request_id"], capture.WorkspaceID, args["review_task_id"])
	if err != nil || reserved.State != "RESERVED" || reserved.BaseRevision != capture.Revision {
		t.Fatalf("could not reserve the exact snapshot before materialization: %+v, %v", reserved, err)
	}
	if _, err := os.Lstat(reserved.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot reservation unexpectedly created files: %v", err)
	}
	binding, err := BindCoordinator(reserved.Repository)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	const prepare = "coordinator_prepare_capture_snapshot"
	if _, err := fixture.Exec(`CREATE TRIGGER interrupt_review_snapshot BEFORE UPDATE OF state ON workspaces
		WHEN OLD.strategy='READ_ONLY_SNAPSHOT' AND OLD.state='PROVISIONING' AND NEW.state='READY'
		BEGIN SELECT RAISE(ABORT,'fixture snapshot finalization loss'); END`); err != nil {
		t.Fatal(err)
	}
	var refused store.Workspace
	if err := callProductiveCoordinator(ctx, control, prepare, args, &refused); err == nil {
		t.Fatal("fixture snapshot finalized despite the injected interruption")
	}
	if _, err := fixture.Exec(`DROP TRIGGER interrupt_review_snapshot`); err != nil {
		t.Fatal(err)
	}
	interrupted, err := db.Workspace(grant.ProjectID, reserved.ID)
	if err != nil || interrupted.State != "PROVISIONING" || interrupted.AdminID == "" || interrupted.BaseRevision != capture.Revision {
		t.Fatalf("snapshot interruption did not retain custody of the materialized directory: %+v, %v", interrupted, err)
	}
	replacement := replaceManagedCoordinatorFixture(t, ctx, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"),
		grant.ArtifactGitExecutable, binding, grant, grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase,
		"--allow-workspace-capture", "--snapshot-reviewer-profile", grant.SnapshotReviewerProfile,
		"--allow-reviewer-interruption", "--allow-team-artifact-admission")
	if err := callProductiveCoordinator(ctx, control, prepare, args, &refused); err == nil {
		t.Fatal("displaced grant could still prepare the reserved snapshot")
	}
	next := connectProductiveArtifactCoordinator(t, ctx, replacement.NativeSocket, replacement.WritableCodexProfile, binding.Workspace(replacement.Version), true)
	var view struct {
		Work store.FreshWork `json:"fresh_work"`
	}
	if err := callProductiveCoordinator(ctx, next, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Work.State != "READY" || view.Work.Truncated || len(view.Work.Tasks) != 1 {
		t.Fatalf("replacement could not discover the pending review: %+v, %v", view.Work, err)
	}
	choice := view.Work.Tasks[0]
	want := store.FreshWorkSnapshot{WorkspaceID: reserved.ID, SourceWorkspaceID: capture.WorkspaceID, Revision: capture.Revision,
		State: "PROVISIONING", PrepareRequestID: args["request_id"]}
	if choice.TaskID != args["review_task_id"] || choice.ExpectedVersion != version || choice.CaptureSnapshot == nil || *choice.CaptureSnapshot != want {
		t.Fatalf("replacement lost the exact preparation request: %+v, snapshot=%+v", choice, choice.CaptureSnapshot)
	}
	if _, err := fixture.Exec(`UPDATE missions SET status='BLOCKED' WHERE id=?`, replacement.MissionID); err != nil {
		t.Fatal(err)
	}
	var blocked struct {
		Work store.FreshWork `json:"fresh_work"`
	}
	if err := callProductiveCoordinator(ctx, next, "coordinator_context", map[string]string{}, &blocked); err != nil ||
		len(blocked.Work.Tasks) != 1 || blocked.Work.Tasks[0].CaptureSnapshot == nil ||
		blocked.Work.Tasks[0].CaptureSnapshot.State != "PROVISIONING" || blocked.Work.Tasks[0].CaptureSnapshot.PrepareRequestID != "" {
		t.Fatalf("blocked mission advertised a snapshot preparation request: %+v, %v", blocked.Work, err)
	}
	if _, err := fixture.Exec(`UPDATE missions SET status='ACTIVE' WHERE id=?`, replacement.MissionID); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, next, prepare, map[string]string{
		"request_id": "different-snapshot-request", "source_workspace_id": capture.WorkspaceID, "review_task_id": choice.TaskID,
	}, &refused); err == nil {
		t.Fatal("replacement could reserve a second snapshot for the same review")
	}
	args["request_id"], args["source_workspace_id"], args["review_task_id"] = choice.CaptureSnapshot.PrepareRequestID,
		choice.CaptureSnapshot.SourceWorkspaceID, choice.TaskID
	t.Logf("replacement grant %d recovered exact preparation request %s for interrupted snapshot %s at %s",
		replacement.Version, choice.CaptureSnapshot.PrepareRequestID, reserved.ID, reserved.BaseRevision)
	return replacement, next, interrupted
}

func checkFailedCaptureReviewReadback(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, assignment core.Assignment, reservation, outbox, turn string, capture store.WorkspaceArtifactCapture, snapshotDir string,
) {
	t.Helper()
	worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, true)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.conn.CloseNow()
	worker.threadID = assignment.SessionID
	text := "Fixture finding for the captured calculator. The exported addition function lacks a documentation comment."
	if capture.ScopeJSON != "" {
		verifyOpenEndedBatchFixture(t, ctx, snapshotDir, true)
		text = "Independent calculator check failed on the captured revision: Add(13, -6) returns 19, expected 7. Correct Add and rerun the signed and empty batch checks."
	}
	args := map[string]string{
		"project_id": grant.ProjectID, "task_id": assignment.TaskID, "assignment_id": assignment.ID, "session_id": assignment.SessionID,
		"generation": fmt.Sprint(assignment.Generation), "outbox_id": outbox, "queued_message_id": turn,
		"payload": "Fixture review handoff. No model output or decision.", "kind": store.IndependentReviewGate, "outcome": "FAIL", "review_text": text,
	}
	var claim map[string]string
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_complete_native_handoff", args, &claim); err != nil ||
		claim["assurance"] != "CLAIM" || claim["review_artifact_id"] == "" {
		t.Fatalf("failed review fixture did not persist the exact report: %+v, %v", claim, err)
	}
	var context struct {
		Pending []store.PendingNativeReview `json:"pending_native_reviews"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &context); err != nil ||
		len(context.Pending) != 1 || context.Pending[0].EvidenceID != claim["review_artifact_id"] || context.Pending[0].Outcome != "FAIL" {
		t.Fatalf("coordinator could not discover the failed report: %+v, %v", context, err)
	}
	var report store.NativeReviewArtifact
	if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{
		"task_id": assignment.TaskID, "evidence_id": claim["review_artifact_id"],
	}, &report); err != nil || report.DecisionState != "FAILED_REVIEW_CLAIM" || report.ClaimOutcome != "FAIL" || report.Text != text ||
		report.AttestedRevision != "" || report.SnapshotRevision != capture.Revision ||
		report.SnapshotCapture == nil || report.SnapshotCapture.SourceWorkspaceID != capture.WorkspaceID ||
		report.SnapshotCapture.SHA256 != capture.SHA256 || report.SnapshotCapture.Path != capture.Path {
		t.Fatalf("coordinator failed-report readback lost its exact capture or claim: %+v, %v", report, err)
	}
	status, err := db.StatusForProject(assignment.TaskID, grant.ProjectID)
	ref, ok := status["submitted_review_artifact"].(map[string]string)
	if err != nil || status["state"] != core.Verifying || !ok || ref["claim_outcome"] != "FAIL" {
		t.Fatalf("failed review did not remain a claim awaiting disposition: %+v, %v", status, err)
	}
	t.Logf("fixture review evidence %s digest %s remains FAIL/CLAIM on candidate %s", report.EvidenceID, report.SHA256, report.SnapshotRevision)
	peerArtifact := capture
	if capture.ScopeJSON != "" {
		measured, err := capture.OpenEndedMeasurement()
		if err != nil {
			t.Fatal(err)
		}
		peerArtifact.Path, peerArtifact.SHA256 = measured.Files[0].Path, measured.Files[0].SHA256
	}
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "mixed" {
		peerArtifact.Path = mixedPeerPath
		peerArtifact.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(mixedPeerBytes)))
	} else {
		peerArtifact.ScopeJSON = ""
	}
	peer := prepareFreshFixturePeer(t, ctx, control, "settlement-peer", peerArtifact)
	settle := map[string]string{"reservation_id": reservation, "evidence_id": report.EvidenceID}
	var settlement map[string]string
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_failed_capture_review", settle, &settlement); err == nil {
		t.Fatalf("settlement released a reviewer still executing: %+v", settlement)
	}
	var interrupted store.NativeInterruptAttempt
	if err := callProductiveCoordinator(ctx, control, "coordinator_interrupt_reviewer", map[string]string{
		"reservation_id": reservation, "turn_id": turn, "request_id": "stop-exact-anonymous-reviewer",
	}, &interrupted); err != nil || interrupted.State != "OBSERVED" {
		t.Fatalf("could not observe the exact reviewer interruption: %+v, %v", interrupted, err)
	}
	var launch struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", peer, &launch); err == nil {
		t.Fatalf("native interruption alone released an unsettled review slot: %+v", launch)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_failed_capture_review", map[string]string{
		"reservation_id": reservation, "evidence_id": core.NewID(),
	}, &settlement); err == nil {
		t.Fatal("unrelated evidence settled the original reviewer")
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_failed_capture_review", settle, &settlement); err != nil ||
		settlement["settlement"] != "OBSERVED" || settlement["settled_turn_id"] != turn || settlement["assignment_id"] != assignment.ID {
		t.Fatalf("settlement lost the original reviewer binding: %+v, %v", settlement, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_failed_capture_review", settle, &settlement); err != nil ||
		settlement["settlement"] != "ALREADY_RECORDED" || settlement["settled_turn_id"] != turn {
		t.Fatalf("settlement did not replay exactly: %+v, %v", settlement, err)
	}
	if !isCaptureRepairFixture(os.Getenv(freshWriterProbe)) {
		if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", peer, &launch); err != nil ||
			launch.Reservation.State != store.NativeWorkerObserved || launch.Reservation.NativeSessionID == assignment.SessionID || launch.Turn == "" {
			t.Fatalf("a ready peer did not get the released slot: %+v, %v", launch, err)
		}
		t.Logf("capacity one started peer writer %s turn %s after exact failed-review settlement", launch.Reservation.NativeSessionID, launch.Turn)
	}
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil {
		t.Fatal(err)
	}
	for _, item := range inventory.Assignments {
		if item.AssignmentID == assignment.ID && item.TaskState == core.Verifying && item.AssignmentState == "HANDOFF" && item.SettledTurnID == turn {
			t.Logf("failed review %s settled original turn %s while retaining assignment %s and snapshot custody", report.EvidenceID, turn, assignment.ID)
			if isCaptureRepairFixture(os.Getenv(freshWriterProbe)) {
				checkAuthorizedCaptureRepair(t, ctx, db, grant, control, reservation, report, capture, peer)
			}
			return
		}
	}
	t.Fatalf("failed review did not retain its settled handoff: %+v", inventory)
}

func checkAuthorizedCaptureRepair(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, reservation string, report store.NativeReviewArtifact, capture store.WorkspaceArtifactCapture, peer map[string]any,
) {
	t.Helper()
	source, err := db.Workspace(grant.ProjectID, capture.WorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	if reboundValidatorFixture() {
		rejectReboundValidatorFixtureIntegration(t, ctx, grant, control, source.Repository, capture)
	}
	const corrected = "package calculator\n\n// Add returns the sum of a and b.\nfunc Add(a, b int) int { return a + b }\n"
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(corrected)))
	reason := "Add a documentation comment to the exported addition function."
	harness := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
	args := []string{"task", "authorize-capture-repair", "--project-root", source.Repository,
		"--reservation", reservation, "--evidence", report.EvidenceID, "--expected-version", fmt.Sprint(report.Version),
		"--revision", report.SnapshotRevision, "--review-sha256", report.SHA256}
	openEnded := capture.ScopeJSON != ""
	path, digest := capture.Path, "sha256:"+sha
	if openEnded {
		args = append(args, "--open-ended")
		path, digest = "calculator.go", ""
		reason = "Make Add(13, -6) return 7 and preserve signed and empty batch behavior."
	} else {
		args = append(args, "--repaired-sha256", sha)
	}
	authorize := func(reason string, confirmed bool) (store.CaptureRepair, error) {
		call := append(append([]string{}, args...), "--reason", reason)
		if confirmed {
			call = append(call, "--confirm")
		}
		var result store.CaptureRepair
		output, err := exec.CommandContext(ctx, harness, call...).CombinedOutput()
		if err != nil {
			return result, fmt.Errorf("capture repair CLI: %w: %s", err, output)
		}
		err = json.Unmarshal(output, &result)
		return result, err
	}
	if _, err := authorize(reason, false); err == nil {
		t.Fatal("unconfirmed operator command admitted a repair")
	}
	repair, err := authorize(reason, true)
	if err != nil || repair.TaskID == "" || repair.Rejected.EvidenceID != report.EvidenceID || repair.Profile.Name != "implementation-engineer" {
		t.Fatalf("could not authorize the exact capture repair: %+v, %v", repair, err)
	}
	if again, err := authorize(reason, true); err != nil || again != repair {
		t.Fatalf("operator repair replay changed the task or finding: %+v, %v", again, err)
	}
	if _, err := authorize("Replace the entire file.", true); err == nil {
		t.Fatal("changed operator instructions reused the repair authorization")
	}
	var updatedReport store.NativeReviewArtifact
	if err := callProductiveCoordinator(ctx, control, "coordinator_review_artifact", map[string]string{
		"task_id": report.TaskID, "evidence_id": report.EvidenceID,
	}, &updatedReport); err != nil || updatedReport.AuthorizedRepairTask != repair.TaskID || updatedReport.ClaimOutcome != "FAIL" {
		t.Fatalf("coordinator could not recover the authorized repair from its failed report: %+v, %v", updatedReport, err)
	}
	if finding, err := db.Finding(repair.Rejected.FindingID, grant.ProjectID); err != nil ||
		finding["source_revision"] != capture.Revision || finding["task_id"] != capture.TaskID || finding["status"] != "OPEN" {
		t.Fatalf("repair finding lost its original candidate binding: %+v, %v", finding, err)
	}
	var w store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": "capture-repair-worktree"}, &w); err != nil ||
		w.State != "READY" || w.ID == source.ID || w.BaseRevision != source.BaseRevision {
		t.Fatalf("could not prepare the isolated repair worktree: %+v, %v", w, err)
	}
	binding, err := BindCoordinator(source.Repository)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`UPDATE workspaces SET base_revision=? WHERE id=?`, capture.Revision, w.ID); err != nil {
		t.Fatal(err)
	}
	baseError := "approved base and pool"
	if openEnded {
		baseError = "delegated base and managed pool"
	}
	if _, err := db.ReserveFreshWriter(grant, "wrong-repair-base", w.ID, repair.TaskID, 1); err == nil ||
		!strings.Contains(err.Error(), baseError) {
		t.Fatalf("durable repair reservation did not enforce its approved base: %v", err)
	}
	if _, err := fixture.Exec(`UPDATE workspaces SET base_revision=? WHERE id=?`, w.BaseRevision, w.ID); err != nil {
		t.Fatal(err)
	}
	var legacy store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", map[string]any{
		"request_id": "legacy-capture-repair", "workspace_id": w.ID, "task_id": repair.TaskID, "expected_version": 1,
	}, &legacy); err == nil {
		t.Fatalf("legacy provisioning reserved the fresh-only repair task: %+v", legacy)
	}
	var launch struct {
		Reservation store.NativeWorkerReservation
		Turn        string `json:"started_turn_id"`
		Delivery    map[string]string
		Generation  int
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", map[string]any{
		"request_id": "launch-capture-repair", "workspace_id": w.ID, "task_id": repair.TaskID, "expected_version": 1,
	}, &launch); err != nil || launch.Reservation.State != store.NativeWorkerObserved || launch.Turn == "" {
		t.Fatalf("fresh repair did not start: %+v, %v", launch, err)
	}
	a := core.Assignment{ID: launch.Delivery["assignment_id"], TaskID: repair.TaskID,
		SessionID: launch.Reservation.NativeSessionID, Generation: launch.Generation}
	if _, err := db.ReserveWorkspaceCandidate(w, capture.Revision); err == nil {
		t.Fatal("generic preservation reserved a bound repair worktree without its exact capture")
	}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, a, launch.Delivery["outbox_id"])
	directive, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || directive.CaptureRepair == nil || *directive.CaptureRepair != repair.Rejected ||
		directive.AgentDefinition == nil || directive.AgentDefinition.AgentDefinitionRef != repair.Profile ||
		directive.Artifact == nil || directive.Artifact.Path != capture.Path ||
		(openEnded && store.Marshal(directive.Artifact.OpenEnded) != capture.ScopeJSON) ||
		(!openEnded && directive.Artifact.ExpectedSHA256 != sha) {
		t.Fatalf("fresh repair lost its exact finding, rejected candidate, profile or output policy: %+v, %v", receipt, err)
	}
	t.Logf("protected repair task %s finding %s rejected %s and started fresh session %s turn %s",
		repair.TaskID, repair.Rejected.FindingID, capture.Revision, a.SessionID, launch.Turn)
	worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = worker.conn.CloseNow() })
	worker.threadID = a.SessionID
	readArgs := map[string]string{"project_id": grant.ProjectID, "task_id": a.TaskID, "assignment_id": a.ID,
		"session_id": a.SessionID, "generation": fmt.Sprint(a.Generation), "outbox_id": launch.Delivery["outbox_id"],
		"prerequisite_git_evidence_id": report.EvidenceID, "prerequisite_git_path": path}
	var rejected store.CommittedPrerequisite
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", readArgs, &rejected); err != nil {
		t.Fatalf("fresh repair could not read its frozen rejected capture: %v", err)
	}
	body, err := base64.StdEncoding.DecodeString(rejected.Base64)
	if err != nil || rejected.EvidenceID != report.EvidenceID || rejected.TaskID != capture.TaskID ||
		rejected.Revision != capture.Revision || rejected.Path != path || fmt.Sprintf("%x", sha256.Sum256(body)) != rejected.SHA256 {
		t.Fatalf("repair read returned incorrect rejected source: %+v, %v", rejected, err)
	}
	readArgs["prerequisite_git_path"] = "unrelated.go"
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", readArgs, &rejected); err == nil {
		t.Fatal("repair read released a path outside its rejected capture")
	}
	readArgs["prerequisite_git_path"] = path
	readArgs["prerequisite_git_evidence_id"] = core.NewID()
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", readArgs, &rejected); err == nil {
		t.Fatal("repair read released unrelated evidence")
	}
	readArgs["prerequisite_git_evidence_id"] = report.EvidenceID
	readArgs["outbox_id"] = core.NewID()
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", readArgs, &rejected); err == nil {
		t.Fatal("repair read released rejected evidence outside its exact native delivery")
	}
	readArgs["outbox_id"] = launch.Delivery["outbox_id"]
	if _, err := fixture.Exec(`INSERT INTO runtime_state(key,value) VALUES('restore_pending','fixture')`); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", readArgs, &rejected); err == nil {
		t.Fatal("repair read bypassed restore custody")
	}
	if _, err := fixture.Exec(`DELETE FROM runtime_state WHERE key='restore_pending'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadCommittedPrerequisite(grant.ProjectID, a, launch.Delivery["outbox_id"], report.EvidenceID, path,
		func(store.CommittedPrerequisiteTarget) ([]byte, error) { return []byte("wrong digest"), nil }); err == nil {
		t.Fatal("repair read released bytes with a changed digest")
	}
	if _, err := db.ReadCommittedPrerequisite(grant.ProjectID, a, launch.Delivery["outbox_id"], report.EvidenceID, path,
		func(store.CommittedPrerequisiteTarget) ([]byte, error) {
			return make([]byte, store.MaxCommittedPrerequisiteBytes+1), nil
		}); err == nil {
		t.Fatal("repair read released oversized bytes")
	}
	t.Log("repair writer read the exact rejected Git blob; foreign path, evidence and delivery denied")
	stopCaptureFixtureTurn(t, ctx, grant, control, w, launch.Reservation.ID, a.SessionID, launch.Turn, "coordinator_interrupt_writer")
	if err := os.WriteFile(filepath.Join(w.Directory, path), []byte(corrected), 0600); err != nil {
		t.Fatal(err)
	}
	if openEnded {
		if err := os.WriteFile(filepath.Join(w.Directory, "calculator_test.go"), []byte(openEndedCalculatorTest), 0600); err != nil {
			t.Fatal(err)
		}
		writeOpenEndedBatchFixture(t, w.Directory)
	}
	if openEnded {
		submitOpenEndedFixtureHandoff(t, ctx, grant, a, launch.Delivery["outbox_id"], launch.Turn)
	} else if _, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: a, OutboxID: launch.Delivery["outbox_id"], QueueID: launch.Turn,
		Payload: "Fixture repaired bytes after confirmed interruption. No model output or decision.",
		Kind:    store.CommittedArtifactGate, Outcome: "UNKNOWN", Digest: digest,
	}); err != nil {
		t.Fatal(err)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, a.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var revised store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": w.ID, "task_id": a.TaskID, "expected_version": target.Version,
	}, &revised); err != nil || revised.State != "PRESERVED" || revised.Revision == capture.Revision || (!openEnded && revised.SHA256 != sha) {
		t.Fatalf("could not preserve the changed repair candidate: %+v, %v", revised, err)
	}
	if openEnded {
		var found bool
		revised, found, err = db.WorkspaceArtifactCapture(w)
		if err != nil || !found || revised.ScopeJSON != capture.ScopeJSON || revised.SHA256 == capture.SHA256 {
			t.Fatalf("repair modified the frozen scope or lost its new manifest: %+v, %v", revised, err)
		}
		var direct map[string]any
		if err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
			"task_id": revised.TaskID, "expected_version": revised.TaskVersion, "revision": revised.Revision,
		}, &direct); err == nil || !strings.Contains(err.Error(), "requires protected closeout") {
			t.Fatalf("direct acceptance did not enforce protected repair closeout: %+v, %v", direct, err)
		}
	} else if _, err := db.CoordinatorAcceptCommittedArtifact(grant, target, store.CommittedArtifactObservation{
		Path: capture.Path, Revision: revised.Revision, SHA256: sha, Size: int64(len(corrected)),
	}, func() error {
		t.Fatal("unreviewed repair reached final Git confirmation")
		return nil
	}); err == nil || err.Error() != "repair acceptance requires protected capture repair closeout" {
		t.Fatalf("generic repair acceptance bypassed protected closeout: %v", err)
	}
	reviewer := checkFreshCapturedReview(t, ctx, db, grant, control, a.SessionID, revised, corrected, "repaired-capture-review", true, false, nil)
	checkCaptureRepairCloseout(t, ctx, db, grant, control, source.Repository, report, repair, revised, reviewer, peer)
}

func stopCaptureFixtureTurn(t *testing.T, ctx context.Context, grant store.CoordinatorGrant, control *productiveTaskObserver,
	w store.Workspace, reservation, session, turn, method string,
) {
	t.Helper()
	deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		observed, err := nativecontrol.InspectWithTurn(deadline, grant.NativeSocket, w.Directory, session)
		if err == nil && observed.State == nativecontrol.Observed && observed.Turn != nil && observed.Turn.ID == turn {
			if observed.Turn.Status != "inProgress" {
				return
			}
			if observed.Thread.Status == "active" {
				var interrupted store.NativeInterruptAttempt
				err := callProductiveCoordinator(ctx, control, method, map[string]string{
					"reservation_id": reservation, "turn_id": turn, "request_id": "stop-fixture-" + reservation,
				}, &interrupted)
				if err == nil && interrupted.State == "OBSERVED" {
					return
				}
				t.Fatalf("could not verify fixture quiescence: %+v, %v", interrupted, err)
			}
		}
		select {
		case <-deadline.Done():
			t.Fatal("exact fixture turn did not become observable")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func checkCaptureRepairCloseout(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver,
	root string, rejected store.NativeReviewArtifact, repair store.CaptureRepair, revised store.WorkspaceArtifactCapture, review captureReviewRun, peer map[string]any,
) {
	t.Helper()
	harness := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
	inventory, truncated, err := db.CoordinatorNativeAssignmentInventory(ctx, grant)
	if err != nil || truncated {
		t.Fatalf("cannot identify exact original reservations: %+v, %v", inventory, err)
	}
	reservations := make(map[string]string)
	for _, item := range inventory {
		reservations[item.TaskID] = item.ReservationID
	}
	mixed := os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "mixed"
	prerequisites := []string{repair.Rejected.SourceTaskID, rejected.TaskID}
	var dependentID string
	var successor store.TeamInstance
	if mixed {
		prerequisites = append(prerequisites, peer["task_id"].(string))
		successor = admitMixedIntegrationSuccessor(t, ctx, control, prerequisites, revised.ScopeJSON)
		dependentID = successor.Stages[0].TaskID
	} else {
		dependent, err := db.CoordinatorAdmitTask(grant, "closeout-dependent", "Consume the approved candidate and review",
			"TEST", core.RoleImplementation, prerequisites)
		if err != nil || dependent.State != core.Pending {
			t.Fatalf("could not admit a dependent on the original handoffs: %+v, %v", dependent, err)
		}
		dependentID = dependent.ID
	}
	closeArgs := []string{"task", "close-capture-repair", "--project-root", root,
		"--task", repair.TaskID, "--workspace", revised.WorkspaceID, "--expected-version", fmt.Sprint(revised.TaskVersion),
		"--revision", revised.Revision, "--finding-version", "1", "--confirm"}
	if output, err := exec.CommandContext(ctx, harness, closeArgs...).CombinedOutput(); err == nil ||
		!strings.Contains(string(output), "awaiting its independent review acceptance") {
		t.Fatalf("repair closeout did not require the exact review attestation: %s, %v", output, err)
	}
	reviewText := "Fixture review. The repaired Git blob includes the required Add comment."
	if revised.ScopeJSON != "" {
		verifyOpenEndedBatchFixture(t, ctx, review.Workspace.Directory, false)
		reviewText = "Independent checks passed on the corrected Git snapshot. Add(13, -6) returns 7, signed batches sum correctly, an empty batch returns zero, and the guide includes the verified example."
	}
	claim, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: review.Assignment, OutboxID: review.OutboxID, QueueID: review.TurnID,
		Payload: "Synthetic review handoff for exact fixture bytes", Kind: store.IndependentReviewGate, Outcome: "PASS",
		ReviewText: reviewText,
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CoordinatorNativeReviewArtifact(grant, review.Assignment.TaskID, claim["review_artifact_id"])
	if err != nil || report.SnapshotRevision != revised.Revision {
		t.Fatalf("new report lost its corrected revision: %+v, %v", report, err)
	}
	approval := []string{"task", "approve-review", "--project-root", root,
		"--git", grant.ArtifactGitExecutable, "--task", report.TaskID, "--expected-version", fmt.Sprint(report.Version),
		"--reviewer", rejected.WorkerSessionID, "--revision", revised.Revision, "--evidence", report.EvidenceID,
		"--review-sha256", report.SHA256, "--submitted-artifact", "--explanation", "Disposable test attestation of exact fixture report",
		"--confirm"}
	if revised.ScopeJSON != "" {
		approval = append(approval, openEndedFixtureCheckFlags()...)
		if output, err := exec.CommandContext(ctx, harness, approval...).CombinedOutput(); err == nil ||
			!strings.Contains(string(output), "requires settlement of the exact fresh reviewer turn") {
			t.Fatalf("open-ended approval did not require exact settlement: %s, %v", output, err)
		}
		stopCaptureFixtureTurn(t, ctx, grant, control, review.Workspace, review.ReservationID, review.Assignment.SessionID, review.TurnID, "coordinator_interrupt_reviewer")
		var settled map[string]string
		if err := callProductiveCoordinator(ctx, control, "coordinator_settle_capture_review", map[string]string{
			"reservation_id": review.ReservationID, "evidence_id": report.EvidenceID,
		}, &settled); err != nil || settled["settled_turn_id"] != review.TurnID {
			t.Fatalf("settle open-ended re-review: %+v, %v", settled, err)
		}
	}
	if output, err := exec.CommandContext(ctx, harness, approval...).CombinedOutput(); err != nil {
		t.Fatalf("protected fixture re-review failed: %s, %v", output, err)
	}
	withRebind := append(append([]string{}, closeArgs...), "--rebind-dependents")
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "rebound-explicit" {
		invalid := append(append([]string{}, withRebind...), "--require-integration-target", "refs/heads/agent-harness/foreign")
		if output, err := exec.CommandContext(ctx, harness, invalid...).CombinedOutput(); err == nil ||
			!strings.Contains(string(output), "required validator integration must match") {
			t.Fatalf("repair closeout accepted a foreign target: %s, %v", output, err)
		}
		withRebind = append(withRebind, "--require-integration-target", grant.IntegrationTarget)
	}
	if revised.ScopeJSON == "" {
		current, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, review.Workspace.Directory, review.Assignment.SessionID)
		if err != nil || current.State != nativecontrol.Observed || current.Turn == nil || current.Turn.ID != review.TurnID || current.Turn.Status != "inProgress" {
			t.Fatalf("corrected review fixture did not retain an active turn after attestation: %+v, %v", current, err)
		}
		if output, err := exec.CommandContext(ctx, harness, withRebind...).CombinedOutput(); err == nil ||
			!strings.Contains(string(output), "requires quiescence on each bound terminal turn") {
			t.Fatalf("repair closeout accepted an active corrected review: %s, %v", output, err)
		}
		stopCaptureFixtureTurn(t, ctx, grant, control, review.Workspace, review.ReservationID, review.Assignment.SessionID, review.TurnID, "coordinator_interrupt_reviewer")
	}
	if mixedOpenEndedFixture() {
		waitForColdRepairSource(t, ctx, db, grant, reservations[repair.Rejected.SourceTaskID])
	}
	if output, err := exec.CommandContext(ctx, harness, closeArgs...).CombinedOutput(); err == nil ||
		!strings.Contains(string(output), "requires explicit approval to rebind dependent tasks") {
		t.Fatalf("repair closeout silently rewired the dependent: %s, %v", output, err)
	}
	unchanged, err := db.StatusForProject(repair.TaskID, grant.ProjectID)
	if err != nil || unchanged["state"] != core.Verifying {
		t.Fatalf("failed closeout did not roll back repair acceptance: %+v, %v", unchanged, err)
	}
	closeRepair := func(args []string) store.CaptureRepairCloseout {
		t.Helper()
		var result store.CaptureRepairCloseout
		output, err := exec.CommandContext(ctx, harness, args...).CombinedOutput()
		if err != nil || json.Unmarshal(output, &result) != nil {
			t.Fatalf("repair closeout failed: %s, %v", output, err)
		}
		return result
	}
	if revised.ScopeJSON != "" {
		binding, err := BindCoordinator(root)
		if err != nil {
			t.Fatal(err)
		}
		move := func(ref, revision, old string) {
			t.Helper()
			if output, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "update-ref", ref, revision, old).CombinedOutput(); err != nil {
				t.Fatalf("inject or restore fixture ref drift: %s, %v", output, err)
			}
		}
		for _, candidate := range [][3]string{
			{"refs/agent-harness/candidates/" + repair.Rejected.SourceWorkspaceID, repair.Rejected.Revision, revised.Revision},
			{revised.Ref, revised.Revision, repair.Rejected.Revision},
		} {
			move(candidate[0], candidate[2], candidate[1])
			if output, err := exec.CommandContext(ctx, harness, withRebind...).CombinedOutput(); err == nil ||
				!strings.Contains(string(output), "could not lock the exact Git refs") {
				t.Fatalf("repair closeout accepted ref drift: %s, %v", output, err)
			}
			move(candidate[0], candidate[1], candidate[2])
		}
		faults, err := sql.Open("sqlite", binding.Database)
		if err != nil {
			t.Fatal(err)
		}
		defer faults.Close()
		if _, err := faults.Exec(`CREATE TRIGGER fail_repair_acceptance BEFORE INSERT ON events
			WHEN NEW.kind='COMMITTED_ARTIFACT_VERIFIED' BEGIN SELECT RAISE(ABORT,'fixture verification write failure'); END `); err != nil {
			t.Fatal(err)
		}
		if output, err := exec.CommandContext(ctx, harness, withRebind...).CombinedOutput(); err == nil ||
			!strings.Contains(string(output), "fixture verification write failure") {
			t.Fatalf("failed verification must abort the entire closeout: %s, %v", output, err)
		}
		var versions int
		if err := faults.QueryRow("SELECT count(*) FROM committed_artifact_verifications WHERE task_id=?", repair.TaskID).Scan(&versions); err != nil || versions != 0 {
			t.Fatalf("failed repair acceptance left a durable verification row: %d, %v", versions, err)
		}
		finding, err := db.Finding(repair.Rejected.FindingID, grant.ProjectID)
		if err != nil || finding["status"] != "OPEN" {
			t.Fatalf("failed repair acceptance disposed the original finding: %+v, %v", finding, err)
		}
		if _, err := faults.Exec("DROP TRIGGER fail_repair_acceptance"); err != nil {
			t.Fatal(err)
		}
	}
	result := closeRepair(withRebind)
	wantRebound := 2
	if reboundValidatorFixture() {
		wantRebound = 3
	}
	if result.EvidenceID == "" || result.SourceTaskID != repair.Rejected.SourceTaskID ||
		result.ReviewTaskID != rejected.TaskID || result.ReboundEdges != wantRebound || closeRepair(withRebind) != result {
		t.Fatalf("repair closeout or replay lost exact task and evidence bindings: %+v", result)
	}
	for _, id := range []string{result.SourceTaskID, result.ReviewTaskID} {
		status, err := db.StatusForProject(id, grant.ProjectID)
		if err != nil || status["state"] != core.Superseded || status["superseded_by_task_id"] != repair.TaskID || status["acceptance"] != nil {
			t.Fatalf("rejected work was not explicitly superseded: %+v, %v", status, err)
		}
	}
	status, err := db.StatusForProject(repair.TaskID, grant.ProjectID)
	if err != nil || status["state"] != core.Accepted {
		t.Fatalf("corrected capture was not accepted: %+v, %v", status, err)
	}
	var archiveView NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &archiveView); err != nil || archiveView.Truncated {
		t.Fatalf("could not inspect archive obligations after protected closeout: %+v, %v", archiveView, err)
	}
	if !slices.ContainsFunc(archiveView.Assignments, func(item NativeAssignmentStatus) bool {
		return item.ReservationID == review.ReservationID && item.ArchiveRequired && item.TaskState == core.Accepted &&
			item.ExecutionSlot == "RELEASED" && item.SettledTurnID == review.TurnID
	}) {
		t.Fatalf("settled accepted reviewer disappeared before archive: %+v", archiveView)
	}
	var next struct {
		State         string
		Prerequisites []struct {
			TaskID string `json:"task_id"`
			State  string
		}
	}
	wantState := core.Ready
	if mixed {
		wantState = core.Pending
	}
	if err := callProductiveCoordinator(ctx, control, "task_get", map[string]string{"project_id": grant.ProjectID, "task_id": dependentID}, &next); err != nil ||
		next.State != wantState || len(next.Prerequisites) != len(prerequisites) {
		t.Fatalf("explicit rebind did not preserve the dependent's prerequisites: %+v, %v", next, err)
	}
	for _, prerequisite := range next.Prerequisites {
		if mixed && prerequisite.TaskID == peer["task_id"] && prerequisite.State == core.Ready {
			continue
		}
		if prerequisite.State != core.Accepted || (prerequisite.TaskID != repair.TaskID && prerequisite.TaskID != report.TaskID) {
			t.Fatalf("dependent has a prerequisite outside the accepted repair pair: %+v", prerequisite)
		}
	}
	finding, err := db.Finding(result.FindingID, grant.ProjectID)
	if err != nil || finding["disposition"] != "VERIFIED" {
		t.Fatalf("original finding did not close with the corrected evidence: %+v, %v", finding, err)
	}
	original, err := db.CoordinatorNativeReviewArtifact(grant, rejected.TaskID, rejected.EvidenceID)
	if err != nil || original.DecisionState != "SUPERSEDED_REVIEW_CLAIM" || original.AttestedRevision != "" || original.SHA256 != rejected.SHA256 {
		t.Fatalf("superseded report lost its original claim: %+v, %v", original, err)
	}
	t.Logf("fixture repair accepted exact capture %s with evidence %s; superseded tasks %s and %s; disposed finding %s",
		result.Revision, result.EvidenceID, result.SourceTaskID, result.ReviewTaskID, result.FindingID)
	if reboundValidatorFixture() {
		checkReboundValidatorFixtureIntegration(t, ctx, db, grant, control, root, revised, result, review)
	}
	if revised.ScopeJSON != "" && !mixed {
		return
	}

	var preparedSuccessor store.Workspace
	if mixed && revised.ScopeJSON == "" {
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{
			"request_id": "mixed-successor-worktree",
		}, &preparedSuccessor); err != nil || preparedSuccessor.State != "READY" {
			t.Fatalf("could not prepare the unbound successor worktree: %+v, %v", preparedSuccessor, err)
		}
	}
	grant, control = checkCaptureCleanupAfterReplacement(t, ctx, db, grant, control, root, rejected, revised, report, review.TurnID, reservations)
	checkSupersededTeamRetirement(t, ctx, control, root, result, rejected.SnapshotRevision)
	if mixed {
		checkMixedRepairIntegration(t, ctx, db, grant, control, root, revised, result, peer, successor, preparedSuccessor.ID, report)
	}
}

func waitForColdRepairSource(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, reservation string) {
	t.Helper()
	source, err := db.FreshRecoveryTarget(grant, reservation)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		observation, err := nativecontrol.InspectQuiescentManagedWorker(ctx, grant.NativeSocket,
			source.Workspace.Directory, source.Profile, source.Assignment.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if observation.State == nativecontrol.Unknown && observation.Reason == "native_archive_background_terminals_unconfirmed" &&
			observation.Thread != nil && observation.Thread.Status == "notLoaded" &&
			observation.Turn != nil && observation.Turn.ID == source.StartedTurnID {
			observer, err := connectProductiveTaskObserverWithCapabilities(ctx, grant.NativeSocket, source.Profile, true, true)
			if err != nil {
				t.Fatal(err)
			}
			defer observer.conn.CloseNow()
			frame, err := observer.requestFrame(ctx, "thread/backgroundTerminals/list",
				map[string]any{"threadId": source.Assignment.SessionID, "limit": 1})
			if err != nil {
				t.Fatal(err)
			}
			var reply struct {
				Code    int
				Message string
			}
			if json.Unmarshal(frame.Error, &reply) != nil || len(reply.Message) > 240 {
				t.Fatalf("cold background-terminal inventory did not return a bounded RPC error")
			}
			t.Logf("Cold native inventory returned %d %q (result present: %t)", reply.Code,
				strings.ReplaceAll(reply.Message, source.Assignment.SessionID, "<thread>"), frame.Result != nil)
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("repair source did not reach the cold native inventory boundary: %s", store.Marshal(observation))
		case <-ticker.C:
		}
	}
}

func checkSupersededTeamRetirement(t *testing.T, ctx context.Context, control *productiveTaskObserver, root string,
	closeout store.CaptureRepairCloseout, oldRevision string,
) {
	t.Helper()
	var inventory store.TeamInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_teams", map[string]string{}, &inventory); err != nil || inventory.Truncated {
		t.Fatalf("could not discover the repaired team's lifecycle: %+v, %v", inventory, err)
	}
	var team store.TeamInstance
	for _, candidate := range inventory.Teams {
		if slices.ContainsFunc(candidate.Stages, func(stage store.TeamStageTask) bool { return stage.TaskID == closeout.SourceTaskID }) {
			team = candidate
			break
		}
	}
	if team.ID == "" || len(team.Stages) != 1 || team.Stages[0].State != core.Superseded {
		t.Fatalf("repaired team's original stage is missing: %+v", team)
	}
	binding, err := BindCoordinator(root)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`UPDATE capture_repair_closeouts SET response=json_set(response,'$.revision',?) WHERE task_id=?`, oldRevision, closeout.TaskID); err != nil {
		t.Fatal(err)
	}
	const tool = "coordinator_team_set_state"
	args := map[string]any{"team_id": team.ID, "expected_version": team.Lifecycle.Version, "state": "RETIRED"}
	var retired store.TeamInstance
	if err := callProductiveCoordinator(ctx, control, tool, args, &retired); err == nil || !strings.Contains(err.Error(), "verified repair closeout") {
		t.Fatalf("team retired with inconsistent supersession evidence: %+v, %v", retired, err)
	}
	if _, err := fixture.Exec(`UPDATE capture_repair_closeouts SET response=? WHERE task_id=?`, store.Marshal(closeout), closeout.TaskID); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, tool, args, &retired); err != nil || retired.ID != team.ID ||
		retired.Lifecycle.State != "RETIRED" || retired.Lifecycle.Version != team.Lifecycle.Version+1 || !slices.Equal(retired.Stages, team.Stages) {
		t.Fatalf("verified repair did not support retirement of the original team: %+v, %v", retired, err)
	}
	args["expected_version"] = retired.Lifecycle.Version
	var replay store.TeamInstance
	if err := callProductiveCoordinator(ctx, control, tool, args, &replay); err != nil || replay.Lifecycle != retired.Lifecycle || !slices.Equal(replay.Stages, retired.Stages) {
		t.Fatalf("retired team replay changed the original stage: %+v, %v", replay, err)
	}
	t.Logf("coordinator retired team %s at version %d after verified repair of superseded stage %s",
		team.ID, retired.Lifecycle.Version, closeout.SourceTaskID)
}

func checkCaptureCleanupAfterReplacement(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver,
	root string, rejected store.NativeReviewArtifact, accepted store.WorkspaceArtifactCapture, acceptedReport store.NativeReviewArtifact,
	reviewTurn string, reservations map[string]string,
) (store.CoordinatorGrant, *productiveTaskObserver) {
	t.Helper()
	type cleanupItem struct {
		ID    string `json:"workspace_id"`
		State string
	}
	cleanupPass := func(id string) []cleanupItem {
		t.Helper()
		var result struct{ Workspaces []cleanupItem }
		if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup_pass", map[string]any{"request_id": id, "limit": 2}, &result); err != nil {
			t.Fatal(err)
		}
		return result.Workspaces
	}
	if items := cleanupPass("superseded-before-archive"); len(items) != 0 {
		t.Fatalf("cleanup selected work before exact native archive: %+v", items)
	}
	binding, err := BindCoordinator(root)
	if err != nil {
		t.Fatal(err)
	}
	flags := []string{"--allow-workspace-cleanup", "--allow-managed-writer-retirement", "--allow-snapshot-cleanup",
		"--snapshot-reviewer-profile", grant.SnapshotReviewerProfile}
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "mixed" {
		budget := "3"
		if accepted.ScopeJSON != "" {
			budget = "5"
			flags = append(flags, "--allow-open-ended-git", "--integration-recipe", grant.IntegrationRecipePath, "--confirm-integration-snapshot-custody")
		}
		flags = append(flags, "--allow-team-artifact-admission", "--allow-workspace-capture", "--allow-writer-interruption", "--allow-reviewer-interruption",
			"--integration-target", grant.IntegrationTarget, "--allow-integration-acceptance", "--max-provision-attempts", budget)
	}
	replacement := replaceManagedCoordinatorFixture(t, ctx, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), grant.ArtifactGitExecutable,
		binding, grant, grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase, flags...)
	var displaced WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_completed_managed_writer",
		map[string]string{"reservation_id": reservations[rejected.SnapshotCapture.SourceTaskID]}, &displaced); err == nil {
		t.Fatal("displaced coordinator retained writer archive authority")
	}
	grant = replacement
	control = connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, binding.Workspace(grant.Version), true)
	var view struct {
		Available          bool
		WriterRetirement   bool                              `json:"managed_writer_retirement_delegated"`
		ReviewerRetirement bool                              `json:"reviewer_retirement_delegated"`
		WorkspaceCleanup   bool                              `json:"workspace_cleanup_delegated"`
		Progress           store.MissionProgress             `json:"mission_progress"`
		Budget             store.NativeWorkerProvisionBudget `json:"worker_provision_budget"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]any{}, &view); err != nil ||
		!view.Available || !view.WriterRetirement || !view.ReviewerRetirement || !view.WorkspaceCleanup {
		t.Fatalf("replacement coordinator lost delegated retirement or cleanup: %+v, %v", view, err)
	}
	if view.Progress.NativeExecution != (store.MissionNativeExecution{ProvisionAttempts: 4, FreshProvisionAttempts: 4, FreshStartIntents: 4, FreshStartReceipts: 4}) ||
		view.Budget.Limit == 0 || view.Budget.Used != 0 {
		t.Fatalf("replacement conflated mission history with the new grant's budget: %+v", view)
	}
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil ||
		inventory.Truncated || len(inventory.Assignments) != 3 || inventory.Assignments[0].ReservationID != reservations[acceptedReport.TaskID] {
		t.Fatalf("replacement did not retain reviewer archive priority: %+v, %v", inventory, err)
	}
	var writerObligation, supersededWriter NativeAssignmentStatus
	for _, item := range inventory.Assignments[1:] {
		if !item.ArchiveRequired || item.CurrentGrant || item.ExecutionSlot != "RELEASED" || item.TurnID == "" || item.TurnID != item.SettledTurnID {
			t.Fatalf("replacement did not discover the exact settled writer: %+v", item)
		}
		if item.TaskState == core.Accepted {
			writerObligation = item
		} else if item.TaskState == core.Superseded {
			supersededWriter = item
		}
	}
	if writerObligation.ReservationID != reservations[accepted.TaskID] || writerObligation.WorkspaceID != accepted.WorkspaceID ||
		supersededWriter.ReservationID != reservations[rejected.SnapshotCapture.SourceTaskID] ||
		supersededWriter.WorkspaceID != rejected.SnapshotCapture.SourceWorkspaceID {
		t.Fatalf("replacement lost an accepted or superseded writer obligation: %+v", inventory)
	}
	t.Logf("replacement grant %d discovered prior writer reservation %s on settled turn %s after the accepted reviewer",
		grant.Version, writerObligation.ReservationID, writerObligation.TurnID)
	archive := func(reservation, tool string) {
		t.Helper()
		if reservation == "" {
			t.Fatal("missing original reservation")
		}
		var result WorkerStatus
		err := callProductiveCoordinator(ctx, control, tool, map[string]string{"reservation_id": reservation}, &result)
		if err != nil || result.Execution != "OBSERVED_ARCHIVED" {
			t.Fatalf("superseded archive failed for %s: %+v, %v", reservation, result, err)
		}
	}
	archive(reservations[rejected.TaskID], "coordinator_retire_reviewer")
	archive(supersededWriter.ReservationID, "coordinator_retire_completed_managed_writer")
	snapshot, err := db.Workspace(grant.ProjectID, rejected.SnapshotWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	source, err := db.Workspace(grant.ProjectID, rejected.SnapshotCapture.SourceWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	const request = "superseded-repair-cleanup"
	for _, items := range [][]cleanupItem{cleanupPass(request), cleanupPass(request)} {
		states := make(map[string]string)
		for _, item := range items {
			states[item.ID] = item.State
		}
		if len(items) != 2 || states[snapshot.ID] != "REMOVED" || states[source.ID] != "REMOVED" {
			t.Fatalf("cleanup pass lost the original workspace pair: %+v", items)
		}
	}
	for _, workspace := range []store.Workspace{snapshot, source} {
		if _, err := os.Lstat(workspace.Directory); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("superseded workspace remains at %s: %v", workspace.ID, err)
		}
		current, err := db.Workspace(grant.ProjectID, workspace.ID)
		if err != nil || current.State != "REMOVED" || current.Attempts != 1 {
			t.Fatalf("cleanup replay lost the exact removal: %+v, %v", current, err)
		}
	}
	ref := "refs/agent-harness/candidates/" + source.ID
	revision, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "rev-parse", "--verify", ref).Output()
	if err != nil || strings.TrimSpace(string(revision)) != rejected.SnapshotRevision {
		t.Fatalf("original candidate ref was lost: %s, %v", revision, err)
	}
	original, err := db.CoordinatorNativeReviewArtifact(grant, rejected.TaskID, rejected.EvidenceID)
	if err != nil || original.DecisionState != "SUPERSEDED_REVIEW_CLAIM" || original.SHA256 != rejected.SHA256 {
		t.Fatalf("original failed report was lost: %+v, %v", original, err)
	}
	t.Logf("replacement grant %d removed superseded snapshot %s and writer worktree %s after exact archives; retained ref %s and failed report %s",
		grant.Version, snapshot.ID, source.ID, ref, original.EvidenceID)

	writer, err := db.Workspace(grant.ProjectID, accepted.WorkspaceID)
	if err != nil || writer.State != "READY" {
		t.Fatalf("accepted worktree lost custody before archive: %+v, %v", writer, err)
	}
	reservation := writerObligation.ReservationID
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	var originalTurn string
	if err := fixture.QueryRow(`SELECT settled_turn_id FROM fresh_writer_contexts WHERE reservation_id=?`, reservation).Scan(&originalTurn); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=NULL WHERE reservation_id=?`, reservation); err != nil {
		t.Fatal(err)
	}
	const retireTool = "coordinator_retire_completed_managed_writer"
	args := map[string]any{"reservation_id": reservation, "cleanup_workspace": true}
	var premature WorkerStatus
	if err := callProductiveCoordinator(ctx, control, retireTool, args, &premature); err == nil {
		t.Fatal("replacement archived the accepted writer without its settled turn")
	}
	// Borrow the distinct snapshot ID as an inert wrong turn UUID.
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=?,settled_turn_id=? WHERE reservation_id=?`, snapshot.ID, snapshot.ID, reservation); err != nil {
		t.Fatal(err)
	}
	err = callProductiveCoordinator(ctx, control, retireTool, args, &premature)
	observation := premature.Observation
	if err != nil || premature.Execution != "UNCONFIRMED" || observation == nil ||
		observation.Turn == nil || observation.Turn.ID != originalTurn {
		t.Fatalf("replacement did not refuse a different observed native turn: %s, %v", store.Marshal(observation), err)
	}
	cold := observation.Reason == "native_archive_background_terminals_unconfirmed" &&
		observation.Thread != nil && observation.Thread.Status == "notLoaded"
	if observation.Reason != "archive_requires_exact_goal_free_settled_turn" && !cold {
		t.Fatalf("wrong-turn archive did not preserve the actual terminal turn: %s", store.Marshal(observation))
	}
	var attempted bool
	if err := fixture.QueryRow(`SELECT EXISTS(SELECT 1 FROM writable_worker_retirements WHERE reservation_id=?)`, reservation).Scan(&attempted); err != nil || attempted {
		t.Fatalf("wrong-turn archive left an attempt: %t, %v", attempted, err)
	}
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=?,settled_turn_id=? WHERE reservation_id=?`, originalTurn, originalTurn, reservation); err != nil {
		t.Fatal(err)
	}
	for _, execution := range []string{"OBSERVED_ARCHIVED", "ARCHIVE_RECORDED"} {
		var result struct {
			WorkerStatus
			Cleanup struct {
				State    string
				Attempts int `json:"cleanup_attempts"`
			} `json:"workspace_cleanup"`
		}
		if err := callProductiveCoordinator(ctx, control, retireTool, args, &result); err != nil ||
			result.Execution != execution || result.Cleanup.State != "REMOVED" || result.Cleanup.Attempts != 1 {
			t.Fatalf("accepted worktree archive or cleanup readback failed: %+v, %v", result, err)
		}
	}
	if _, err := os.Lstat(writer.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accepted worktree remained after cleanup: %v", err)
	}
	revision, err = exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", root, "rev-parse", "--verify", accepted.Ref).Output()
	if err != nil || strings.TrimSpace(string(revision)) != accepted.Revision {
		t.Fatalf("accepted candidate ref was lost: %s, %v", revision, err)
	}
	t.Logf("replacement grant %d archived accepted fresh turn %s, removed worktree %s once and retained revision %s",
		grant.Version, originalTurn, writer.ID, accepted.Revision)

	reviewer := reservations[acceptedReport.TaskID]
	reviewArgs := map[string]string{"reservation_id": reviewer}
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=? WHERE reservation_id=?`, writer.ID, reviewer); err != nil {
		t.Fatal(err)
	}
	var wrongReview WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", reviewArgs, &wrongReview); err == nil ||
		!strings.Contains(err.Error(), "settled snapshot reviewer archive requires its original delivered native turn") {
		t.Fatalf("replacement did not reject a mismatched review settlement: %+v, %v", wrongReview, err)
	}
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET settled_turn_id=? WHERE reservation_id=?`, reviewTurn, reviewer); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(`CREATE TRIGGER interrupt_accepted_snapshot_archive BEFORE UPDATE OF archived ON workspace_native_reviewers
		WHEN NEW.archived=1 BEGIN SELECT RAISE(ABORT,'fixture snapshot archive finalization loss'); END`); err != nil {
		t.Fatal(err)
	}
	var archived, replay WorkerStatus
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", reviewArgs, &archived); err == nil ||
		!strings.Contains(err.Error(), "fixture snapshot archive finalization loss") {
		t.Fatalf("accepted snapshot archive did not reach the injected finalization loss: %v", err)
	}
	var pending bool
	if err := fixture.QueryRow(`SELECT r.archived=0 AND EXISTS(
		SELECT 1 FROM snapshot_reviewer_archive_attempts attempt WHERE attempt.reservation_id=r.reservation_id)
		FROM workspace_native_reviewers r WHERE r.reservation_id=?`, reviewer).Scan(&pending); err != nil || !pending {
		t.Fatalf("interrupted snapshot archive lost its one-shot attempt: %t, %v", pending, err)
	}
	if _, err := fixture.Exec(`DROP TRIGGER interrupt_accepted_snapshot_archive`); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", reviewArgs, &archived); err != nil ||
		archived.Execution != "OBSERVED_ARCHIVED" || archived.Observation == nil || archived.Observation.Turn == nil ||
		archived.Observation.Turn.ID != reviewTurn {
		t.Fatalf("replacement did not archive the exact settled reviewer: %+v, %v", archived, err)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_retire_reviewer", reviewArgs, &replay); err != nil ||
		replay.Execution != "OBSERVED_ARCHIVED" || replay.Observation != nil || replay.Provision.ID != reviewer {
		t.Fatalf("archive replay lost its durable result: %+v, %v", replay, err)
	}
	acceptedSnapshot, err := db.Workspace(grant.ProjectID, acceptedReport.SnapshotWorkspaceID)
	if err != nil {
		t.Fatal(err)
	}
	var removed struct {
		ID       string `json:"workspace_id"`
		State    string
		Attempts int `json:"cleanup_attempts"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_cleanup", map[string]any{
		"workspace_id": acceptedSnapshot.ID, "expected_version": acceptedSnapshot.Version,
	}, &removed); err != nil || removed.ID != acceptedSnapshot.ID || removed.State != "REMOVED" || removed.Attempts != 1 {
		t.Fatalf("could not remove the archived accepted snapshot: %+v, %v", removed, err)
	}
	if _, err := os.Lstat(acceptedSnapshot.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("accepted review snapshot remained after cleanup: %v", err)
	}
	retained, err := db.CoordinatorNativeReviewArtifact(grant, acceptedReport.TaskID, acceptedReport.EvidenceID)
	if err != nil || retained.DecisionState != "ACCEPTANCE_RECORDED" || retained.SHA256 != acceptedReport.SHA256 ||
		retained.AttestedRevision != accepted.Revision || retained.Text != acceptedReport.Text {
		t.Fatalf("accepted review lost its exact report after cleanup: %+v, %v", retained, err)
	}
	t.Logf("replacement grant %d archived settled reviewer turn %s, removed snapshot %s and retained accepted report %s",
		grant.Version, reviewTurn, acceptedSnapshot.ID, retained.EvidenceID)
	return grant, control
}

func prepareFreshFixturePeer(t *testing.T, ctx context.Context, control *productiveTaskObserver,
	name string, capture store.WorkspaceArtifactCapture,
) map[string]any {
	t.Helper()
	profile := store.AgentDefinitionRef{Name: "implementation-engineer", Version: 1}
	artifact := store.TeamStageArtifact{Path: capture.Path, ExpectedSHA256: capture.SHA256}
	if capture.ScopeJSON != "" {
		scope, err := store.ParseOpenEndedGitScope(capture.ScopeJSON)
		if err != nil {
			t.Fatal(err)
		}
		scope.Paths = []store.OpenEndedGitPath{{Path: capture.Path, Mode: "100644"}}
		scope.MaxFiles = 1
		check := store.OpenEndedGitCheck{ID: "peer-content", Requirement: "The file identifies the independent integration fixture."}
		scope.Checks = []store.OpenEndedGitCheck{check}
		artifact = store.TeamStageArtifact{OpenEnded: &scope}
	}
	admit := map[string]any{"request_id": name, "objective": "Exercise the released slot in an independent worktree",
		"role": core.RoleImplementation, "required_gate": store.CommittedArtifactGate, "agent_definition": profile, "artifact": artifact}
	var task, replay struct {
		ID      string                   `json:"task_id"`
		State   string                   `json:"admitted_state"`
		Version int                      `json:"admitted_version"`
		Profile store.AgentDefinitionRef `json:"agent_definition"`
		Policy  store.TeamStageArtifact  `json:"artifact"`
	}
	const tool = "coordinator_task_admit"
	if err := callProductiveCoordinator(ctx, control, tool, admit, &task); err != nil ||
		task.ID == "" || task.State != core.Ready || task.Version != 1 || task.Profile != profile || store.Marshal(task.Policy) != store.Marshal(artifact) {
		t.Fatalf("could not admit the pinned ordinary Git writer: %+v, %v", task, err)
	}
	if err := callProductiveCoordinator(ctx, control, tool, admit, &replay); err != nil || store.Marshal(replay) != store.Marshal(task) {
		t.Fatalf("ordinary Git admission did not replay exactly: %+v, %v", replay, err)
	}
	admit["artifact"] = store.TeamStageArtifact{Path: "other-file.txt", ExpectedSHA256: artifact.ExpectedSHA256}
	if err := callProductiveCoordinator(ctx, control, tool, admit, &replay); err == nil || !strings.Contains(err.Error(), "idempotency key reused") {
		t.Fatalf("ordinary Git admission reused a changed policy: %v", err)
	}
	var workspace store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{"request_id": name + "-worktree"}, &workspace); err != nil ||
		workspace.State != "READY" || workspace.ID == capture.WorkspaceID {
		t.Fatalf("could not prepare the independent peer worktree: %+v, %v", workspace, err)
	}
	launch := map[string]any{"request_id": "launch-" + name, "workspace_id": workspace.ID, "task_id": task.ID, "expected_version": task.Version}
	var legacy store.NativeWorkerReservation
	if err := callProductiveCoordinator(ctx, control, "coordinator_provision_workspace_writer", launch, &legacy); err == nil ||
		!strings.Contains(err.Error(), "pinned committed artifact task requires a fresh Git execution") {
		t.Fatalf("legacy provisioning did not fence the ordinary Git writer: %+v, %v", legacy, err)
	}
	t.Logf("coordinator admitted ordinary Git task %s with %s v%d and artifact %s", task.ID, profile.Name, profile.Version, artifact.Path)
	return launch
}

func checkNativeFreshReviewer(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding,
	db *store.Store, grant store.CoordinatorGrant, control *productiveTaskObserver, revision, lab, appData string,
) {
	t.Helper()
	capacity := 2
	signedInLoss := os.Getenv(productiveTaskPreflight) == signedInTransportRecovery
	if signedInLoss {
		capacity = 1
	}
	var limit map[string]int
	if err := callProductiveCoordinator(ctx, control, "coordinator_set_concurrency",
		map[string]int{"expected_version": 1, "limit": capacity}, &limit); err != nil || limit["limit"] != capacity {
		t.Fatalf("could not establish %d execution slots: %v, %v", capacity, limit, err)
	}
	required := core.ProfileRuntime{Provider: "openai", ReasoningEffort: "low"}
	const outputs = "Exact snapshot revision, verification observations and independent findings"
	var profile store.AgentDefinition
	if err := callProductiveCoordinator(ctx, control, "coordinator_agent_publish", map[string]any{
		"name": "fresh-reviewer", "expected_version": 0, "role": core.RoleReviewer,
		"description": "Reviewer of the preserved candidate", "instructions": "Review only the exact snapshot. Report evidence as an independent review.",
		"runtime": required, "capabilities": "Exact-revision code review", "outputs": outputs,
	}, &profile); err != nil || profile.Runtime != required || profile.Outputs != outputs || profile.Capabilities != "Exact-revision code review" {
		t.Fatalf("could not publish the reviewer with its runtime requirements: %+v, %v", profile, err)
	}
	type reviewTask struct {
		ID      string `json:"task_id"`
		Version int    `json:"admitted_version"`
	}
	prepare := func(request string, pin store.AgentDefinitionRef) (reviewTask, store.Workspace, map[string]any) {
		t.Helper()
		var task reviewTask
		objective := "Review the exact disposable Git revision snapshot"
		if signedInLoss {
			objective = "Review review-fixture.txt in the pinned snapshot. Check that its text is Agent Harness independent committed evidence fixture. Report exact text and revision from direct inspection as an INDEPENDENT_REVIEW claim. Do not write files, run builds or change permission settings. Identify any unverified limitation."
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_task_admit", map[string]any{
			"request_id": request, "objective": objective,
			"required_gate": store.IndependentReviewGate, "role": core.RoleReviewer, "agent_definition": pin,
		}, &task); err != nil || task.ID == "" {
			t.Fatalf("could not admit the pinned ad hoc review: %+v, %v", task, err)
		}
		var snapshot store.Workspace
		cmd := exec.CommandContext(ctx, harness, "workspace", "prepare-snapshot", "--project-root", binding.Manifest.ProjectRoot,
			"--git", git, "--workspace-root", grant.WorkspacePrepareRoot, "--mission", grant.MissionID,
			"--base", revision, "--request-id", request, "--confirm")
		if output, err := cmd.CombinedOutput(); err != nil || json.Unmarshal(output, &snapshot) != nil ||
			snapshot.State != "READY" || snapshot.BaseRevision != revision {
			t.Fatalf("could not prepare the exact revision snapshot: %s, %v", output, err)
		}
		return task, snapshot, map[string]any{"request_id": request, "workspace_id": snapshot.ID, "task_id": task.ID, "expected_version": task.Version}
	}
	task, snapshot, args := prepare("fresh-native-review", profile.AgentDefinitionRef)
	if os.Getenv(freshWriterProbe) == "recovery" && os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS") == "1" {
		reservation, outbox, turn := loseNativeFreshAcknowledgement(t, ctx, db, grant, snapshot, "fresh-native-review", task.ID, task.Version, !signedInLoss)
		var replay struct {
			Reservation store.NativeWorkerReservation
			Delivery    map[string]string
			StartedTurn string `json:"started_turn_id"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", args, &replay); err != nil ||
			replay.Reservation.ID != reservation || replay.Delivery["outbox_id"] != outbox || replay.Delivery["state"] != "UNKNOWN" || replay.StartedTurn != "" {
			t.Fatalf("launch replay did not preserve unresolved original delivery: %+v, %v", replay, err)
		}
		args["resume_unclaimed"] = true
		if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", args, &replay); err == nil {
			t.Fatal("claimed uncertain execution accepted an unclaimed resume")
		}
		t.Log("ordinary launch replay preserved UNKNOWN; attempted unclaimed resume was refused")
		if signedInLoss {
			checkSignedInReceiptRecovery(t, ctx, harness, git, binding, db, grant, control, snapshot, task.ID, reservation, outbox, turn, lab, appData)
		} else {
			checkNativeLostFreshReceipt(t, ctx, harness, git, binding, db, grant, control, snapshot, reservation, outbox, turn, false)
		}
		return
	}
	type launchResult struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		Generation  int
		StartedTurn string                        `json:"started_turn_id"`
		Runtime     *core.ProfileRuntime          `json:"observed_runtime"`
		Observation nativecontrol.ProvisionResult `json:"native_observation"`
		Reason      string
	}
	var outcome launchResult
	var resumedTurn string
	if os.Getenv(freshWriterProbe) == "review" {
		resumedTurn = resumeFreshClaimFixture(t, ctx, binding.Database, db, grant, control, "coordinator_launch_fresh_reviewer", args)
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", args, &outcome); err != nil ||
		outcome.Reservation.State != store.NativeWorkerObserved || outcome.Delivery["queued_message_id"] == "" || outcome.Generation != 1 ||
		outcome.StartedTurn == "" || outcome.Runtime == nil || outcome.Runtime.Model == "" || !required.Matches(*outcome.Runtime) {
		t.Fatalf("fresh review could not launch at capacity %d: %+v, %v", capacity, outcome, err)
	}
	if resumedTurn != "" && outcome.StartedTurn != resumedTurn {
		t.Fatalf("readback lost the resumed reviewer turn: %+v", outcome)
	}
	reviewer := outcome.Reservation.NativeSessionID
	observed, err := nativecontrol.InspectWithTurn(ctx, grant.NativeSocket, snapshot.Directory, reviewer)
	if err != nil || observed.State != nativecontrol.Observed || observed.Goal != nil {
		t.Fatalf("fresh review thread and absent Goal not confirmed: %+v, %v", observed, err)
	}
	assignment := core.Assignment{ID: outcome.Delivery["assignment_id"], TaskID: task.ID, SessionID: reviewer, Generation: outcome.Generation}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, assignment, outcome.Delivery["outbox_id"])
	pinned, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || pinned.AgentDefinition == nil || *pinned.AgentDefinition != profile ||
		pinned.SnapshotRevision != revision || receipt["receipt_kind"] != "native_turn" || receipt["native_turn_id"] != outcome.StartedTurn {
		t.Fatalf("fresh review did not receive its pinned profile and candidate: %+v, %v", receipt, err)
	}
	readNativeFreshTaskProfile(t, ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, grant.ProjectID, assignment, outcome.Delivery["outbox_id"], profile)
	var replay launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", args, &replay); err != nil ||
		replay.Reservation.ID != outcome.Reservation.ID || replay.Reservation.NativeSessionID != reviewer ||
		replay.Delivery["queued_message_id"] != outcome.Delivery["queued_message_id"] || replay.StartedTurn != outcome.StartedTurn ||
		replay.Runtime == nil || *replay.Runtime != *outcome.Runtime {
		t.Fatalf("fresh review replay changed the execution: %+v, %v", replay, err)
	}
	var inventory NativeAssignmentInventory
	if err := callProductiveCoordinator(ctx, control, "coordinator_native_assignments", map[string]string{}, &inventory); err != nil ||
		len(inventory.Assignments) != 1 || inventory.Assignments[0].AssignmentID != assignment.ID ||
		!inventory.Assignments[0].FreshExecution || inventory.Assignments[0].StartedTurnID != outcome.StartedTurn {
		t.Fatalf("native assignment inventory lost its acknowledged turn: %+v, %v", inventory, err)
	}
	t.Logf("capacity %d: fresh reviewer %s received turn acknowledgement %s on the exact read-only revision %s",
		capacity, reviewer, outcome.StartedTurn, revision)
	t.Logf("fresh reviewer profile %s v%d observed provider %s, model %s, reasoning effort %s; exact launch replay preserved all three",
		profile.Name, profile.Version, outcome.Runtime.Provider, outcome.Runtime.Model, outcome.Runtime.ReasoningEffort)
	if os.Getenv(freshWriterProbe) == "recovery" {
		checkNativeLostFreshReceipt(t, ctx, harness, git, binding, db, grant, control, snapshot, outcome.Reservation.ID, outcome.Delivery["outbox_id"], outcome.StartedTurn, true)
		return
	}
	incompatible := required
	incompatible.Model = "harness-unavailable-fixture-model"
	var updated store.AgentDefinition
	if err := callProductiveCoordinator(ctx, control, "coordinator_agent_publish", map[string]any{
		"name": profile.Name, "expected_version": profile.Version, "role": core.RoleReviewer,
		"description": profile.Description, "instructions": profile.Instructions, "runtime": incompatible, "outputs": "Changed revision guidance",
	}, &updated); err != nil || updated.Version != profile.Version+1 || updated.Runtime != incompatible {
		t.Fatalf("could not publish the incompatible fixture revision: %+v, %v", updated, err)
	}
	var status struct {
		Pin store.AgentDefinitionRef `json:"agent_definition"`
	}
	if err := callProductiveCoordinator(ctx, control, "task_get", map[string]string{"project_id": grant.ProjectID, "task_id": task.ID}, &status); err != nil ||
		status.Pin != profile.AgentDefinitionRef {
		t.Fatalf("task status did not preserve the earlier profile pin after publication: %+v, %v", status, err)
	}
	_, _, badArgs := prepare("fresh-incompatible-review", updated.AgentDefinitionRef)
	var declined launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", badArgs, &declined); err != nil ||
		declined.Reservation.State != store.NativeWorkerFailedDefinite || declined.Reservation.NativeSessionID != "" ||
		declined.Observation.Attempted || declined.Observation.Reason != "delegated_runtime_does_not_match_profile_requirements" ||
		declined.StartedTurn != "" || len(declined.Delivery) != 0 {
		t.Fatalf("incompatible profile reached native allocation or dispatch: %+v, %v", declined, err)
	}
	secondTask, _, secondArgs := prepare("fresh-peer-review", profile.AgentDefinitionRef)
	var second launchResult
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_reviewer", secondArgs, &second); err != nil ||
		second.Reservation.State != store.NativeWorkerObserved || second.Reservation.NativeSessionID == "" ||
		second.Reservation.NativeSessionID == reviewer || second.StartedTurn == "" || second.StartedTurn == outcome.StartedTurn ||
		second.Generation != 1 || second.Runtime == nil || *second.Runtime != *outcome.Runtime {
		t.Fatalf("a second task pinned to the same profile failed to get a distinct execution: %+v, %v", second, err)
	}
	secondAssignment := core.Assignment{ID: second.Delivery["assignment_id"], TaskID: secondTask.ID, SessionID: second.Reservation.NativeSessionID, Generation: second.Generation}
	secondReceipt, err := db.DirectiveStatusForWorker(grant.ProjectID, secondAssignment, second.Delivery["outbox_id"])
	secondPin, ok := secondReceipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || secondPin.AgentDefinition == nil || *secondPin.AgentDefinition != profile {
		t.Fatalf("the second task lost the original profile pin: %+v, %v", secondReceipt, err)
	}
	t.Logf("profile %s v%d launched distinct reviewer %s with turn %s; incompatible v%d failed before allocation",
		profile.Name, profile.Version, second.Reservation.NativeSessionID, second.StartedTurn, updated.Version)
}

func resumeFreshClaimFixture(t *testing.T, ctx context.Context, database string, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, launch string, args map[string]any,
) string {
	t.Helper()
	fixture, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	setup := `CREATE TRIGGER interrupt_fresh_claim BEFORE UPDATE OF start_directive_digest ON fresh_writer_contexts
		BEGIN SELECT RAISE(ABORT,'fixture interrupts first intent persistence'); END`
	restore := `DROP TRIGGER interrupt_fresh_claim`
	reason := "fixture interrupts first intent persistence"
	if os.Getenv(freshPolicyMismatchProbe) == "1" {
		setup = `CREATE TABLE fixture_fresh_runtime (id TEXT PRIMARY KEY, observed_runtime TEXT NOT NULL);
			CREATE TRIGGER change_fresh_runtime AFTER UPDATE OF observed_runtime ON fresh_writer_contexts
			BEGIN
				INSERT INTO fixture_fresh_runtime VALUES (NEW.reservation_id, NEW.observed_runtime);
				UPDATE fresh_writer_contexts SET observed_runtime=json_set(NEW.observed_runtime,'$.provider','fixture-mismatch')
				WHERE reservation_id=NEW.reservation_id;
			END`
		restore = `DROP TRIGGER change_fresh_runtime;
			UPDATE fresh_writer_contexts SET observed_runtime=(SELECT json_remove(observed_runtime,'$.reasoning_effort')
				FROM fixture_fresh_runtime WHERE id=reservation_id)
			WHERE reservation_id IN (SELECT id FROM fixture_fresh_runtime);
			DROP TABLE fixture_fresh_runtime`
		reason = "provider"
	}
	if _, err := fixture.Exec(setup); err != nil {
		t.Fatal(err)
	}
	type result struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		StartedTurn string `json:"started_turn_id"`
		Reason      string
		Unclaimed   bool `json:"unclaimed_allocation"`
	}
	var paused result
	if err := callProductiveCoordinator(ctx, control, launch, args, &paused); err != nil ||
		paused.Reservation.State != store.NativeWorkerObserved || paused.Reservation.NativeSessionID == "" ||
		!paused.Unclaimed || paused.Delivery != nil || !strings.Contains(paused.Reason, reason) {
		t.Fatalf("failed first submission did not retain one unclaimed native allocation: %+v, %v", paused, err)
	}
	t.Logf("original allocation %s stopped before claim: %s", paused.Reservation.ID, paused.Reason)
	if _, err := fixture.Exec(restore); err != nil {
		t.Fatal(err)
	}
	var readback result
	if err := callProductiveCoordinator(ctx, control, launch, args, &readback); err != nil ||
		!readback.Unclaimed || readback.Delivery != nil || readback.Reservation.ID != paused.Reservation.ID {
		t.Fatalf("ordinary replay changed preclaim custody: %+v, %v", readback, err)
	}
	discover := func() store.NativeWorkerRequest {
		t.Helper()
		var view struct {
			Requests []store.NativeWorkerRequest `json:"recent_worker_requests"`
		}
		if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil {
			t.Fatal(err)
		}
		for _, item := range view.Requests {
			if item.ID == paused.Reservation.ID {
				return item
			}
		}
		t.Fatalf("coordinator lost the allocation from durable readback: %+v", view)
		return store.NativeWorkerRequest{}
	}
	mission, err := db.CoordinatorMissionAvailability(grant)
	if err != nil {
		t.Fatal(err)
	}
	setPaused := func(version int, held bool) {
		t.Helper()
		var outcome map[string]any
		if err := callProductiveCoordinator(ctx, control, "coordinator_set_mission_paused",
			map[string]any{"expected_version": version, "paused": held}, &outcome); err != nil {
			t.Fatal(err)
		}
	}
	setPaused(mission.Version, true)
	if held := discover(); held.UnclaimedFresh == nil || held.UnclaimedFresh.ResumeUnclaimed {
		t.Fatalf("paused mission lost the allocation or advertised a resume: %+v", held)
	}
	setPaused(mission.Version+1, false)
	if paused.Reservation.Role == core.RoleReviewer {
		var hold store.WorkerDispatchHold
		setHold := func(version int, held bool) {
			t.Helper()
			if err := callProductiveCoordinator(ctx, control, "coordinator_set_worker_dispatch_hold", map[string]any{
				"reservation_id": paused.Reservation.ID, "expected_version": version, "held": held,
			}, &hold); err != nil || hold.Held != held {
				t.Fatalf("could not update the original reviewer's dispatch hold: %+v, %v", hold, err)
			}
		}
		setHold(0, true)
		if held := discover(); held.UnclaimedFresh == nil || held.UnclaimedFresh.ResumeUnclaimed {
			t.Fatalf("worker hold lost the allocation or advertised a resume: %+v", held)
		}
		setHold(hold.Version, false)
	}
	recovered := discover()
	if recovered.UnclaimedFresh == nil || !recovered.UnclaimedFresh.ResumeUnclaimed ||
		recovered.UnclaimedFresh.TaskID != args["task_id"] || recovered.UnclaimedFresh.ExpectedVersion != args["expected_version"] ||
		recovered.WorkspaceID != args["workspace_id"] || recovered.RequestID != args["request_id"] {
		t.Fatalf("coordinator could not reconstruct the exact fresh launch: %+v", recovered)
	}
	wrong := map[string]any{"request_id": "unrelated-resume", "workspace_id": args["workspace_id"], "task_id": args["task_id"],
		"expected_version": args["expected_version"], "resume_unclaimed": true}
	if err := callProductiveCoordinator(ctx, control, launch, wrong, &readback); err == nil {
		t.Fatal("resume accepted an unrelated launch request")
	}
	resume := map[string]any{"request_id": recovered.RequestID, "workspace_id": recovered.WorkspaceID,
		"task_id": recovered.UnclaimedFresh.TaskID, "expected_version": recovered.UnclaimedFresh.ExpectedVersion,
		"resume_unclaimed": recovered.UnclaimedFresh.ResumeUnclaimed}
	var resumed result
	if err := callProductiveCoordinator(ctx, control, launch, resume, &resumed); err != nil ||
		resumed.Reservation.ID != paused.Reservation.ID || resumed.Reservation.NativeSessionID != paused.Reservation.NativeSessionID ||
		resumed.Unclaimed || resumed.StartedTurn == "" {
		t.Fatalf("resuming did not start the original native allocation: %+v, %v", resumed, err)
	}
	budget, err := db.CoordinatorNativeWorkerProvisionBudget(grant)
	if err != nil || budget.Used != 1 {
		t.Fatalf("resuming the allocation spent another provision attempt: %+v, %v", budget, err)
	}
	if err := callProductiveCoordinator(ctx, control, launch, resume, &readback); err == nil {
		t.Fatal("resume accepted a previously claimed allocation")
	}
	if claimed := discover(); claimed.UnclaimedFresh != nil {
		t.Fatalf("claimed execution still advertised unclaimed recovery: %+v", claimed)
	}
	t.Logf("exact resume used original %s reservation %s, thread %s and turn %s with one provision attempt",
		resumed.Reservation.Role, resumed.Reservation.ID, resumed.Reservation.NativeSessionID, resumed.StartedTurn)
	return resumed.StartedTurn
}

func readNativeFreshTaskProfile(t *testing.T, ctx context.Context, socket, home, project string, assignment core.Assignment, outbox string, profile store.AgentDefinition) {
	t.Helper()
	worker, err := connectProductiveTaskObserver(ctx, socket, home, true)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.conn.CloseNow()
	worker.threadID = assignment.SessionID
	var delivery struct {
		Context store.DirectiveTaskContext `json:"task_context"`
	}
	if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", map[string]string{
		"project_id": project, "task_id": assignment.TaskID, "assignment_id": assignment.ID,
		"session_id": assignment.SessionID, "generation": fmt.Sprint(assignment.Generation), "outbox_id": outbox,
	}, &delivery); err != nil || delivery.Context.AgentDefinition == nil || *delivery.Context.AgentDefinition != profile {
		t.Fatalf("native delivery did not expose the exact specialist guidance: %+v, %v", delivery, err)
	}
	t.Logf("native task delivery returned %s v%d with outputs %q", profile.Name, profile.Version, profile.Outputs)
}

// Only the disposable fixtures use this sender. It never reads the turn/start reply.
func loseNativeFreshAcknowledgement(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	snapshot store.Workspace, request, task string, version int, anonymous bool,
) (string, string, string) {
	t.Helper()
	reservation, err := db.ReserveFreshSnapshotReviewer(grant, request, snapshot.ID, task, version)
	if err != nil || !reservation.Fresh {
		t.Fatalf("fresh test reservation: %+v, %v", reservation, err)
	}
	required, err := db.FreshExecutionRuntime(grant, reservation.ID)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := nativecontrol.PrepareFreshSnapshotReviewer(ctx, grant.NativeSocket, snapshot.Directory, grant.SnapshotReviewerProfile, required)
	if err != nil || observed.State != nativecontrol.Observed || observed.Runtime == nil {
		t.Fatalf("isolated reviewer preparation: %+v, %v", observed, err)
	}
	reservation, err = db.FinishFreshNativeWorker(grant, reservation.ID, store.NativeWorkerObserved, observed.ThreadID, observed.Runtime)
	if err != nil {
		t.Fatal(err)
	}
	client, err := connectProductiveTaskObserverWithCapabilities(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, anonymous, true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.conn.CloseNow()
	_, outbox, directive, err := db.ClaimFreshExecution(grant, reservation, task, version, func(assignment core.Assignment, outbox, objective string, _ bool) string {
		directive := taskDirective(grant.ProjectID, assignment, outbox, objective)
		if !anonymous {
			directive += ". " + freshReceiptInstruction
		}
		return directive
	})
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(directive)))
	client.request++
	payload, err := json.Marshal(map[string]any{"id": client.request, "method": "turn/start", "params": map[string]any{
		"threadId": reservation.NativeSessionID, "clientUserMessageId": outbox, "cwd": snapshot.Directory,
		"approvalPolicy": "on-request", "approvalsReviewer": "user", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false},
		"model": observed.Runtime.Model, "effort": observed.Runtime.ReasoningEffort,
		"input": []map[string]any{{"type": "text", "text": directive, "text_elements": []any{}}},
	}})
	if err != nil || client.conn.Write(ctx, websocket.MessageText, payload) != nil {
		t.Fatal("fixture native send unconfirmed")
	}
	var accepted nativecontrol.TurnState
	for deadline := time.Now().Add(8 * time.Second); ; {
		accepted, err = nativecontrol.InspectFreshSubmission(ctx, grant.NativeSocket, snapshot.Directory, grant.SnapshotReviewerProfile, reservation.NativeSessionID, outbox, digest)
		if err == nil {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			t.Fatalf("independent accepted input not found: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := client.conn.CloseNow(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.receive(ctx); err == nil {
		t.Fatal("closed original transport still returned a frame")
	}
	if err := db.SetOutboxState(outbox, "UNKNOWN"); err != nil {
		t.Fatal(err)
	}
	target, err := db.FreshRecoveryTarget(grant, reservation.ID)
	if err != nil || target.DeliveryState != "UNKNOWN" || target.StartedTurnID != "" || target.Digest != digest {
		t.Fatalf("original lost acknowledgement was not fenced: %+v, %v", target, err)
	}
	t.Logf("one native send for outbox %s, accepted turn %s before actual acknowledgement connection loss; persisted UNKNOWN with no receipt", outbox, accepted.ID)
	return reservation.ID, outbox, accepted.ID
}

func checkSignedInReceiptRecovery(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, previous *productiveTaskObserver, snapshot store.Workspace, task, reservation, outbox, turn, lab, appData string,
) {
	t.Helper()
	replacement := replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, grant.WorkspacePrepareRoot, grant.WorkspacePrepareBase,
		"--snapshot-reviewer-profile", grant.SnapshotReviewerProfile, "--allow-workspace-cleanup", "--allow-snapshot-cleanup", "--max-provision-attempts", "1")
	if replacement.MaxConcurrency != 1 || replacement.MaxProvisionAttempts != 1 {
		t.Fatal("replacement expanded the signed-in fixture allowance")
	}
	current := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, binding.Workspace(replacement.Version), false)
	confirmNativeFreshReceiptRecovery(t, ctx, previous, current, replacement.Version, reservation, outbox, turn)
	target, err := db.FreshRecoveryTarget(replacement, reservation)
	if err != nil || target.StartedTurnID != turn || target.OutboxID != outbox || target.Assignment.TaskID != task {
		t.Fatalf("recovered signed-in assignment differs: %+v, %v", target, err)
	}
	wantExecution := store.MissionNativeExecution{ProvisionAttempts: 1, FreshProvisionAttempts: 1, FreshStartIntents: 1, FreshStartReceipts: 1}
	progress, err := db.CoordinatorMissionProgress(replacement)
	if err != nil || progress.NativeExecution != wantExecution {
		t.Fatalf("signed-in recovery changed the original provision, intent or receipt counts: %+v, %v", progress.NativeExecution, err)
	}
	t.Log("recovered signed-in mission retained one provision, one fresh intent and one receipt")
	var artifact store.NativeReviewArtifact
	var terminal windows.Handle
	var announced bool
	for {
		view, err := nativecontrol.InspectWithTurn(ctx, replacement.NativeSocket, snapshot.Directory, target.Assignment.SessionID)
		if err == nil && view.State == nativecontrol.Observed && view.Turn != nil {
			if view.Turn.ID != turn {
				t.Fatal("signed-in recovery observed a different native turn")
			}
			if view.WaitConfirmed {
				if terminal == 0 {
					kind, request := observeRecoveredSignedInApproval(t, ctx, replacement, snapshot, target.Assignment.SessionID, turn)
					if os.Getenv(signedInTransportAttended) != "1" || (kind != "task_delivery_status" && kind != productiveFreshHandoffTool) {
						t.Fatal("native approval requires official client; exact supported disposable tool wait not selected for attendance")
					}
					pending, err := nativecontrol.InspectWithTurn(ctx, replacement.NativeSocket, snapshot.Directory, target.Assignment.SessionID)
					if err != nil || pending.State != nativecontrol.Observed || !pending.WaitConfirmed || pending.Turn == nil || pending.Turn.ID != turn {
						t.Fatal("no current exact native wait after request replay; do not open a stale client")
					}
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) <= 0 || len(turn) < 8 {
						t.Fatal("approval deadline or turn identity unavailable")
					}
					title := "Agent Harness transport recovery " + turn[len(turn)-8:]
					var closeTerminal func()
					terminal, closeTerminal = openDirectWorkerTerminal(t, ctx, replacement.CodexExecutable, replacement.NativeSocket, snapshot.Directory,
						replacement.SnapshotReviewerProfile, appData, t.TempDir(), target.Assignment.SessionID,
						strconv.FormatInt(time.Until(deadline).Milliseconds(), 10), title,
						"This is the original recovered disposable reviewer. Decide the official native prompt only for task_delivery_status or task_complete_native_handoff. Stop on any other request. Leave chat input empty.", filepath.Dir(lab))
					defer closeTerminal()
					fmt.Printf("HARNESS_TRANSPORT_RECOVERY_APPROVAL_CLIENT title=%q turn=%s request=%s tool=%s deadline=%s\n", title, turn, request.RequestID, kind, deadline.UTC().Format(time.RFC3339))
				} else {
					if state, err := windows.WaitForSingleObject(terminal, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
						t.Fatal("official native approval client exited while original turn still waits")
					}
					if !announced {
						fmt.Printf("HARNESS_TRANSPORT_RECOVERY_APPROVAL_WAIT turn=%s\n", turn)
						announced = true
					}
				}
			}
			if view.Turn.Status == "failed" || view.Turn.Status == "interrupted" {
				t.Fatalf("recovered turn ended as %s", view.Turn.Status)
			}
			if view.Turn.Status == "completed" {
				pending, more, err := db.CoordinatorPendingNativeReviews(replacement)
				if err != nil || more || len(pending) != 1 || pending[0].TaskID != task {
					t.Fatalf("original signed-in turn completed without an exact native handoff: %+v, %v", pending, err)
				}
				if err := callProductiveCoordinator(ctx, current, "coordinator_review_artifact", map[string]string{"task_id": task, "evidence_id": pending[0].EvidenceID}, &artifact); err != nil {
					t.Fatal(err)
				}
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal("signed-in original turn handoff remained unconfirmed; no resend or native response")
		case <-time.After(250 * time.Millisecond):
		}
	}
	const expected = "Agent Harness independent committed evidence fixture"
	contents, err := os.ReadFile(filepath.Join(snapshot.Directory, productiveArtifactPath))
	if err != nil || string(contents) != expected+"\n" || artifact.ClaimOutcome != "PASS" || artifact.AssignmentID != target.Assignment.ID ||
		artifact.WorkerSessionID != target.Assignment.SessionID || artifact.SnapshotRevision != snapshot.BaseRevision ||
		!strings.Contains(artifact.Text, expected) || !strings.Contains(artifact.Text, snapshot.BaseRevision) {
		t.Fatalf("native review failed exact fixture verification: %+v, %v", artifact, err)
	}
	t.Logf("original signed-in turn %s submitted revision-bound review %s after replacement, SHA-256 %s", turn, artifact.EvidenceID, artifact.SHA256)
	// The protected decision in this isolated fixture is scripted, after independently checking the real report and file.
	attester := core.NewID()
	if err := db.EnrollSessionForProjectRole(attester, replacement.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, harness, "task", "approve-review", "--project-root", binding.Manifest.ProjectRoot, "--git", git,
		"--task", task, "--expected-version", fmt.Sprint(artifact.Version), "--evidence", artifact.EvidenceID, "--reviewer", attester,
		"--revision", snapshot.BaseRevision, "--review-sha256", artifact.SHA256, "--submitted-artifact",
		"--explanation", "Isolated fixture attestation after exact snapshot and review inspection", "--confirm")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture protected review approval: %s, %v", output, err)
	}
	var retired WorkerStatus
	if err := callProductiveCoordinator(ctx, current, "coordinator_retire_reviewer", map[string]string{"reservation_id": reservation}, &retired); err != nil || retired.Execution != "OBSERVED_ARCHIVED" {
		t.Fatalf("recovered reviewer retirement: %+v, %v", retired, err)
	}
	var removed store.Workspace
	if err := callProductiveCoordinator(ctx, current, "coordinator_workspace_cleanup", map[string]any{"workspace_id": snapshot.ID, "expected_version": snapshot.Version}, &removed); err != nil {
		// A lost cleanup acknowledgement is not authority to repeat removal.
		// Read back the exact disposable store record and physical absence.
		recovered, readErr := readRecoveredSnapshotCleanup(db, replacement, snapshot)
		if readErr != nil {
			t.Fatalf("recovered snapshot cleanup response unconfirmed: %v; exact readback: %v; no resend", err, readErr)
		}
		removed = recovered
		t.Log("cleanup response unconfirmed; scoped durable REMOVED and physical absence independently recovered without resend")
	}
	if removed.State != "REMOVED" {
		t.Fatalf("recovered snapshot cleanup did not reach REMOVED: %s", removed.State)
	}
	if _, err := os.Stat(snapshot.Directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered snapshot directory remains: %v", err)
	}
	var view struct {
		Version  int                   `json:"mission_version"`
		Progress store.MissionProgress `json:"mission_progress"`
	}
	if err := callProductiveCoordinator(ctx, current, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Progress.CompletionState != "READY" || view.Progress.TaskStates[core.Accepted] != 1 ||
		view.Progress.NativeExecution != wantExecution {
		t.Fatalf("recovered mission is not ready for closeout: %+v, %v", view, err)
	}
	var completed map[string]any
	if err := callProductiveCoordinator(ctx, current, "coordinator_mission_complete", map[string]int{"expected_version": view.Version}, &completed); err != nil || completed["completion_state"] != "COMPLETED" {
		t.Fatalf("signed-in recovery mission closeout: %+v, %v", completed, err)
	}
	var retained store.NativeReviewArtifact
	if err := callProductiveCoordinator(ctx, current, "coordinator_review_artifact", map[string]string{"task_id": task, "evidence_id": artifact.EvidenceID}, &retained); err != nil || retained.SHA256 != artifact.SHA256 || retained.Text != artifact.Text || retained.AttestedRevision != snapshot.BaseRevision {
		t.Fatalf("recovered review lost its retained acceptance: %+v, %v", retained, err)
	}
	t.Logf("signed-in recovery fixture mission %s completed after one actual handoff, scripted protected attestation, archive and cleanup; exact retained review %s", replacement.MissionID, artifact.EvidenceID)
}

func readRecoveredSnapshotCleanup(db *store.Store, grant store.CoordinatorGrant, snapshot store.Workspace) (store.Workspace, error) {
	w, obligation, _, err := db.CoordinatorWorkspaceCleanup(grant, snapshot.ID)
	if err != nil {
		return store.Workspace{}, errors.New("current scoped workspace read unavailable")
	}
	if snapshot.State != "READY" || snapshot.Strategy != "READ_ONLY_SNAPSHOT" || snapshot.Pinned ||
		w.ID != snapshot.ID || w.ProjectID != snapshot.ProjectID || w.MissionID != snapshot.MissionID ||
		w.Strategy != snapshot.Strategy || w.Repository != snapshot.Repository || w.WorkstreamID != snapshot.WorkstreamID ||
		w.Directory != snapshot.Directory || w.BaseRevision != snapshot.BaseRevision || w.CreatedAt != snapshot.CreatedAt ||
		w.AdminID != snapshot.AdminID || w.Pinned || w.State != "REMOVED" || w.Version <= snapshot.Version || w.Version-snapshot.Version != 2 ||
		w.Attempts != snapshot.Attempts+1 || obligation != "" {
		return store.Workspace{}, fmt.Errorf("exact cleanup unavailable (state=%s, version=%d, attempts=%d)", w.State, w.Version, w.Attempts)
	}
	if _, err := os.Lstat(snapshot.Directory); !errors.Is(err, os.ErrNotExist) {
		return store.Workspace{}, errors.New("exact snapshot absence unconfirmed")
	}
	if err := db.ValidateCoordinatorGrant(grant); err != nil {
		return store.Workspace{}, errors.New("cleanup observation grant changed")
	}
	return w, nil
}

func checkNativeLostFreshReceipt(t *testing.T, ctx context.Context, harness, git string, binding CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, snapshot store.Workspace, reservation, outbox, turn string, rewind bool,
) {
	t.Helper()
	if rewind {
		rewindFreshReceiptFixture(t, binding.Database, reservation, outbox, turn)
	}
	checkMixedNativeRestore(t, ctx, db, grant, control, snapshot.ID, reservation, outbox)
	type receiptWaitResult struct {
		status map[string]any
		err    error
	}
	var waiting chan receiptWaitResult
	// Only the genuine anonymous acknowledgement-loss fixture exercises the
	// installed worker MCP request while the original durable receipt is absent.
	if !rewind {
		original, err := db.FreshRecoveryTarget(grant, reservation)
		if err != nil || original.StartedTurnID != "" || original.OutboxID != outbox {
			t.Fatalf("original pending receipt unavailable: %+v, %v", original, err)
		}
		worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, true)
		if err != nil {
			t.Fatal(err)
		}
		defer worker.conn.CloseNow()
		worker.threadID = original.Assignment.SessionID
		args := map[string]string{"project_id": grant.ProjectID, "task_id": original.Assignment.TaskID,
			"assignment_id": original.Assignment.ID, "generation": fmt.Sprint(original.Assignment.Generation),
			"session_id": original.Assignment.SessionID, "outbox_id": outbox}
		var initial map[string]any
		if err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", args, &initial); err != nil || initial["state"] != "UNKNOWN" || initial["receipt_digest"] != nil {
			t.Fatalf("original worker receipt was not UNKNOWN: %+v, %v", initial, err)
		}
		args["wait_for_receipt"] = "true"
		waiting = make(chan receiptWaitResult, 1)
		sent := make(chan struct{})
		worker.afterRequestSend = func() { close(sent) }
		go func() {
			var status map[string]any
			err := callProductiveMCP(ctx, worker, "agent_harness", "task_delivery_status", args, &status)
			waiting <- receiptWaitResult{status: status, err: err}
		}()
		select {
		case <-sent:
		case early := <-waiting:
			t.Fatalf("receipt wait request did not send: %+v", early)
		case <-ctx.Done():
			t.Fatal("receipt wait request send remained unconfirmed")
		}
		select {
		case early := <-waiting:
			t.Fatalf("receipt wait completed before recovery: %+v", early)
		case <-time.After(300 * time.Millisecond):
		}
	}
	replacement := replaceManagedCoordinatorFixture(t, ctx, harness, git, binding, grant, "", "",
		"--snapshot-reviewer-profile", grant.SnapshotReviewerProfile)
	current := connectProductiveArtifactCoordinator(t, ctx, grant.NativeSocket, grant.SnapshotReviewerProfile,
		binding.Workspace(replacement.Version), true)
	checkCounts := func(intents, receipts int) {
		t.Helper()
		var view struct {
			Progress store.MissionProgress `json:"mission_progress"`
		}
		want := store.MissionNativeExecution{ProvisionAttempts: 2, FreshProvisionAttempts: 1, FreshStartIntents: intents, FreshStartReceipts: receipts}
		if err := callProductiveCoordinator(ctx, current, "coordinator_context", map[string]string{}, &view); err != nil || view.Progress.NativeExecution != want {
			t.Fatalf("mission counters lost the exact mixed-mode receipt coverage: %+v, %v", view.Progress.NativeExecution, err)
		}
	}
	checkCounts(1, 0)
	name, err := windows.UTF16PtrFromString(snapshot.Directory)
	if err != nil {
		t.Fatal(err)
	}
	// Allow identity readback while denying an exclusive custody check.
	handle, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	var blocked struct {
		Recovery      string
		DeliveryState string `json:"delivery_state"`
		StartedTurnID string `json:"started_turn_id"`
		Reason        string
	}
	err = callProductiveCoordinator(ctx, current, "coordinator_recover_fresh_execution", map[string]string{"reservation_id": reservation}, &blocked)
	if closeErr := windows.CloseHandle(handle); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil || blocked.Recovery != "UNCONFIRMED" || blocked.DeliveryState != "UNKNOWN" || blocked.StartedTurnID != "" ||
		!strings.Contains(blocked.Reason, windows.ERROR_SHARING_VIOLATION.Error()) {
		t.Fatalf("conflicting snapshot handle did not preserve the unresolved receipt: %+v, %v", blocked, err)
	}
	t.Logf("snapshot custody conflict held original receipt %s in UNKNOWN until handle release", outbox)
	if waiting != nil {
		select {
		case early := <-waiting:
			t.Fatalf("receipt wait completed before replacement recovered the receipt: %+v", early)
		default:
		}
	}
	confirmNativeFreshReceiptRecovery(t, ctx, control, current, replacement.Version, reservation, outbox, turn)
	if waiting != nil {
		select {
		case observed := <-waiting:
			if observed.err != nil || observed.status["state"] != "SUBMITTED_UNKNOWN" || observed.status["receipt_wait"] != "OBSERVED" ||
				observed.status["native_turn_id"] != turn || observed.status["queued_message_id"] != turn || observed.status["receipt_digest"] == nil || observed.status["task_context"] == nil {
				t.Fatalf("installed worker MCP wait did not return the exact original recovered receipt: %+v", observed)
			}
			t.Logf("installed anonymous worker wait returned original turn %s and outbox %s after replacement recovery; no new native turn or provision", turn, outbox)
		case <-ctx.Done():
			t.Fatal("original worker receipt wait did not return before fixture deadline")
		}
	}
	checkCounts(1, 1)
	// A pre-digest receipt survives migration with its original typed turn.
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET start_directive_digest=NULL WHERE reservation_id=?`, reservation); err != nil {
		t.Fatal(err)
	}
	checkCounts(0, 1)
}

func checkMixedNativeRestore(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, workspaceID, reservation, outbox string,
) {
	t.Helper()
	call := func(tool string, args map[string]string, result any) {
		t.Helper()
		if err := callProductiveCoordinator(ctx, control, tool, args, result); err != nil {
			t.Fatal(err)
		}
	}
	var legacy store.NativeWorkerReservation
	call("coordinator_provision_reviewer", map[string]string{"request_id": "mixed-restore-legacy"}, &legacy)
	var task struct {
		ID string `json:"task_id"`
	}
	call("coordinator_task_admit", map[string]string{"request_id": "mixed-restore-task", "objective": "Inert legacy restore fixture",
		"role": core.RoleReviewer, "required_gate": "TEST"}, &task)
	var dispatch map[string]any
	call("coordinator_reconcile", map[string]string{"request_id": "mixed-restore-dispatch"}, &dispatch)
	legacyAssignment, legacyOutbox, legacyQueue := productiveTaskDispatch(t, dispatch, task.ID, legacy.NativeSessionID)
	legacyTask, err := db.StatusForProject(task.ID, grant.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	legacyAssignment.Generation, _ = legacyTask["generation"].(int)
	original, err := db.FreshRecoveryTarget(grant, reservation)
	if err != nil || original.OutboxID != outbox || original.Workspace.ID != workspaceID || original.DeliveryState != "UNKNOWN" {
		t.Fatalf("source lacks the exact unresolved fresh start: %+v, %v", original, err)
	}
	generation, err := db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	backup, destination := filepath.Join(root, "backup.db"), filepath.Join(root, "restored", "state.db")
	if err := db.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := store.Restore(backup, destination); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	restoredGeneration, err := restored.DispatchGeneration()
	if err != nil || restoredGeneration != generation+1 {
		t.Fatalf("restore did not advance the dispatch generation: %d, %v", restoredGeneration, err)
	}
	progress, err := restored.ProjectSnapshot(grant.ProjectID)
	if err != nil || progress.DispatchMode != "PAUSED" || progress.AssignmentCapacity["live_assignments"] != 2 {
		t.Fatalf("restore lost mixed execution custody or the pause fence: %+v, %v", progress.AssignmentCapacity, err)
	}
	fresh, err := restored.FreshRecoveryTarget(grant, reservation)
	if err != nil || fresh != original {
		t.Fatalf("restore changed the original fresh start intent: %+v, %v", fresh, err)
	}
	receipt, err := restored.HistoricalDirectiveStatus(grant.ProjectID, legacyAssignment, legacyOutbox)
	if err != nil || receipt["queued_message_id"] != legacyQueue || receipt["state"] != "SUBMITTED_UNKNOWN" {
		t.Fatalf("restore changed the legacy queue receipt: %+v, %v", receipt, err)
	}
	if err := restored.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, restoredGeneration, nil); err == nil ||
		!strings.Contains(err.Error(), "unresolved native directives") {
		t.Fatalf("restore allowed dispatch before mixed receipts were reconciled: %v", err)
	}
	for _, id := range []string{legacyOutbox, fresh.OutboxID} {
		if _, err := restored.ReconcileUnknownOutbox(grant.ProjectID, id, "dispose-"+id,
			"fixture disposition of copied delivery, with no native call from restored database"); err != nil {
			t.Fatal(err)
		}
	}
	report, err := restored.ReconcileReport(grant.ProjectID, "")
	if err != nil || report["restore_pending"] != true || report["restored_active_assignments"] != 2 || report["action"] != "MANUAL_RECONCILE_REQUIRED" {
		t.Fatalf("restore lost copied ownership after delivery disposition: %+v, %v", report, err)
	}
	if err := restored.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, restoredGeneration, nil); err == nil ||
		!strings.Contains(err.Error(), "active assignments retained by restore") {
		t.Fatalf("restore allowed dispatch while copied assignments retained custody: %v", err)
	}
	for _, item := range []core.Assignment{legacyAssignment, fresh.Assignment} {
		if result, err := restored.RecoverStaleAssignment(grant.ProjectID, item.TaskID, item.Generation,
			"fixture quarantined copied assignment in the isolated restore; runtime left untouched"); err != nil || result["state"] != core.Blocked {
			t.Fatalf("restore failed to quarantine the copied assignment: %+v, %v", result, err)
		}
	}
	manifestErr := errors.New("fixture failed to project restored activation")
	if err := restored.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, restoredGeneration, func() (func() error, error) {
		return nil, manifestErr
	}); !errors.Is(err, manifestErr) {
		t.Fatalf("restore resume did not propagate the manifest failure: %v", err)
	}
	report, err = restored.ReconcileReport(grant.ProjectID, "")
	if err != nil || report["restore_pending"] != true || report["restored_active_assignments"] != 0 || report["generation"] != strconv.Itoa(restoredGeneration) ||
		report["dispatch_mode"] != "PAUSED" {
		t.Fatalf("failed resume changed the restored dispatch fence: %+v, %v", report, err)
	}
	if err := restored.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, restoredGeneration, nil); err != nil {
		t.Fatalf("fixture restore could not advance its local dispatch generation after quarantine: %v", err)
	}
	report, err = restored.ReconcileReport(grant.ProjectID, "")
	if err != nil || report["restore_pending"] != false || report["generation"] != strconv.Itoa(restoredGeneration+1) || report["dispatch_mode"] != "ENABLED" {
		t.Fatalf("restored dispatch did not advance and retire its fence: %+v, %v", report, err)
	}
	for _, item := range []core.Assignment{legacyAssignment, fresh.Assignment} {
		if task, err := restored.StatusForProject(item.TaskID, grant.ProjectID); err != nil || task["state"] != core.Blocked {
			t.Fatalf("local resume changed a quarantined task's disposition: %+v, %v", task, err)
		}
	}
	sourceGeneration, err := db.DispatchGeneration()
	sourceView, viewErr := db.ProjectSnapshot(grant.ProjectID)
	if err != nil || viewErr != nil || sourceGeneration != generation || sourceView.DispatchMode != "ENABLED" ||
		sourceView.AssignmentCapacity["live_assignments"] != 2 {
		t.Fatalf("restore changed source dispatch: %d, %v, %v, %v", sourceGeneration, sourceView.DispatchMode, err, viewErr)
	}
	t.Logf("restored generation %d retained legacy queue %s and fresh UNKNOWN outbox %s; the isolated store advanced to generation %d only after fixture quarantine, with no native calls from the clone",
		restoredGeneration, legacyQueue, fresh.OutboxID, restoredGeneration+1)
}

func rewindFreshReceiptFixture(t *testing.T, database, reservation, outbox, turn string) {
	t.Helper()
	// Rewind only the lab's receipt. Codex saw the original request and no
	// native state is altered, duplicated or substituted for history evidence.
	inject, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	defer inject.Close()
	tx, err := inject.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, change := range []struct {
		query string
		id    string
	}{
		{`UPDATE fresh_writer_contexts SET started_turn_id=NULL WHERE reservation_id=? AND started_turn_id=?`, reservation},
		{`UPDATE outbox SET state='UNKNOWN',payload=json_remove(payload,'$.queued_message_id','$.receipt_kind')
			WHERE id=? AND state='SUBMITTED_UNKNOWN' AND json_extract(payload,'$.queued_message_id')=?`, outbox},
	} {
		result, err := tx.Exec(change.query, change.id, turn)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("fixture could not simulate missing receipt: changed %d, %v", n, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func confirmNativeFreshReceiptRecovery(t *testing.T, ctx context.Context, previous, current *productiveTaskObserver,
	grantVersion int, reservation, outbox, turn string,
) {
	t.Helper()
	args := map[string]string{"reservation_id": reservation}
	const recoverTool = "coordinator_recover_fresh_execution"
	var denied map[string]any
	if err := callProductiveCoordinator(ctx, previous, recoverTool, args, &denied); err == nil {
		t.Fatal("displaced coordinator retained fresh recovery access")
	}
	deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		var observed map[string]any
		if err := callProductiveCoordinator(deadline, current, recoverTool, args, &observed); err != nil {
			t.Fatalf("native history recovery was unavailable: %v", err)
		}
		if observed["recovery"] == "OBSERVED" {
			if observed["started_turn_id"] != turn {
				t.Fatalf("native history recovered the wrong turn: %v", observed)
			}
			var replay map[string]any
			if err := callProductiveCoordinator(deadline, current, recoverTool, args, &replay); err != nil ||
				replay["recovery"] != "ALREADY_RECORDED" || replay["started_turn_id"] != turn {
				t.Fatalf("lost-receipt recovery was not idempotent: %v, %v", replay, err)
			}
			t.Logf("replacement grant %d recovered exact native turn %s for outbox %s; displaced grant denied; no resend", grantVersion, turn, outbox)
			return
		}
		if observed["recovery"] != "UNCONFIRMED" || observed["delivery_state"] != "UNKNOWN" {
			t.Fatalf("unexpected native history recovery result: %v", observed)
		}
		select {
		case <-deadline.Done():
			t.Fatalf("native history did not establish the original submission; outbox remains fenced: %v", observed)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func checkPriorFreshCaptureRecovery(t *testing.T, ctx context.Context, db *store.Store, binding CoordinatorBinding, grant store.CoordinatorGrant,
	control *productiveTaskObserver, workspace store.Workspace, reservation string, captureArgs map[string]any,
) {
	t.Helper()
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	const captureTool = "coordinator_workspace_capture_artifact"
	var failed store.WorkspaceArtifactCapture
	checkFreshCaptureReadback(t, ctx, control, captureArgs, "NOT_RESERVED", "")
	if _, err := fixture.Exec(`UPDATE workspace_writer_runtime_routes SET profile_path=? WHERE reservation_id=?`,
		grant.WritableCodexProfile+"-fixture-mismatch", reservation); err != nil {
		t.Fatal(err)
	}
	checkFreshCaptureReadback(t, ctx, control, captureArgs, "UNCONFIRMED", "")
	if err := callProductiveCoordinator(ctx, control, captureTool, captureArgs, &failed); err == nil {
		t.Fatal("replacement capture accepted a changed original writer route")
	}
	if _, found, err := db.WorkspaceArtifactCapture(workspace); err != nil || found {
		t.Fatalf("wrong route reserved a prior writer capture: %v, %v", found, err)
	}
	if _, err := fixture.Exec(`UPDATE workspace_writer_runtime_routes SET profile_path=? WHERE reservation_id=?`,
		grant.WritableCodexProfile, reservation); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Exec(`CREATE TRIGGER interrupt_prior_capture BEFORE UPDATE OF state ON workspace_candidates
		WHEN NEW.state='PRESERVED' BEGIN SELECT RAISE(ABORT,'fixture capture loss'); END`); err != nil {
		t.Fatal(err)
	}
	if err := callProductiveCoordinator(ctx, control, captureTool, captureArgs, &failed); err == nil {
		t.Fatal("interrupted capture unexpectedly finalized")
	}
	pending, found, err := db.WorkspaceArtifactCapture(workspace)
	if err != nil || !found || pending.State != "PENDING" {
		t.Fatalf("replacement capture lost the durable intent: %+v, %v", pending, err)
	}
	checkFreshCaptureReadback(t, ctx, control, captureArgs, "PENDING", pending.Revision)
	ref, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", workspace.Repository, "rev-parse", "--verify", pending.Ref).Output()
	if err != nil || strings.TrimSpace(string(ref)) != pending.Revision {
		t.Fatalf("interrupted capture lost the preserved ref: %q, %v", ref, err)
	}
	if project, err := db.ProjectSnapshot(grant.ProjectID); err != nil || project.AssignmentCapacity["live_assignments"] != 1 {
		t.Fatalf("interrupted capture released the original slot: %+v, %v", project.AssignmentCapacity, err)
	}
	if _, err := fixture.Exec(`DROP TRIGGER interrupt_prior_capture`); err != nil {
		t.Fatal(err)
	}
	t.Logf("replacement reserved the exact writer candidate %s and retained its slot after published-ref finalization was interrupted", pending.Revision)
}

func checkFreshCaptureReadback(t *testing.T, ctx context.Context, control *productiveTaskObserver, captureArgs map[string]any, state, revision string) {
	t.Helper()
	var view struct {
		Assignments []store.ManagedAssignmentReadback `json:"managed_assignments"`
		Truncated   bool                              `json:"managed_assignments_truncated"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_context", map[string]string{}, &view); err != nil ||
		view.Truncated || len(view.Assignments) != 1 {
		t.Fatalf("capture readback lost the owned assignment: %+v, %v", view, err)
	}
	item := view.Assignments[0]
	if item.TaskID != captureArgs["task_id"] || item.WorkspaceID != captureArgs["workspace_id"] ||
		item.Capture == nil || item.Capture.ExpectedVersion != captureArgs["expected_version"] ||
		item.Capture.State != state || item.Capture.Revision != revision {
		t.Fatalf("capture readback did not retain the exact handoff and %s disposition: %+v, capture=%+v", state, item, item.Capture)
	}
	t.Logf("coordinator context reported capture %s for handoff version %d, revision %q", state, item.Capture.ExpectedVersion, revision)
}

func checkOpenEndedFixtureAcceptance(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun,
) {
	t.Helper()
	// Check the exact snapshot source with a trusted test owned by the fixture.
	// The worker's submitted test is preserved as part of the candidate.
	source, err := os.ReadFile(filepath.Join(review.Workspace.Directory, "calculator.go"))
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(freshWriterProbe) == freshOpenEndedIntegration {
		verifyOpenEndedBatchFixture(t, ctx, review.Workspace.Directory, false)
	} else {
		checkOpenEndedCalculator(t, ctx, source)
	}
	claim, err := db.CompleteNativeHandoff(store.NativeHandoff{
		ProjectID: grant.ProjectID, Assignment: review.Assignment, OutboxID: review.OutboxID, QueueID: review.TurnID,
		Payload: "Disposable substitute for an exact-revision review report", Kind: store.IndependentReviewGate, Outcome: "PASS",
		ReviewText: "An independently supplied Go test verified the requested integer sum for the exact snapshot.",
	})
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CoordinatorNativeReviewArtifact(grant, review.Assignment.TaskID, claim["review_artifact_id"])
	if err != nil || report.SnapshotRevision != capture.Revision {
		t.Fatalf("review report lost the exact capture revision: %+v, %v", report, err)
	}
	stopCaptureFixtureTurn(t, ctx, grant, control, review.Workspace, review.ReservationID,
		review.Assignment.SessionID, review.TurnID, "coordinator_interrupt_reviewer")
	var settled map[string]string
	if err := callProductiveCoordinator(ctx, control, "coordinator_settle_capture_review", map[string]string{
		"reservation_id": review.ReservationID, "evidence_id": report.EvidenceID,
	}, &settled); err != nil || settled["settled_turn_id"] != review.TurnID {
		t.Fatalf("settle the exact review turn: %+v, %v", settled, err)
	}
	attester := core.NewID()
	if err := db.EnrollSessionForProjectRole(attester, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	approve := func(revision string, version int, additional ...string) ([]byte, error) {
		args := []string{"task", "approve-review", "--project-root", binding.Manifest.ProjectRoot,
			"--git", grant.ArtifactGitExecutable, "--task", report.TaskID, "--expected-version", fmt.Sprint(version),
			"--reviewer", attester, "--revision", revision, "--evidence", report.EvidenceID, "--review-sha256", report.SHA256,
			"--submitted-artifact", "--explanation", "Test fixture attestation of the independent check", "--confirm"}
		return exec.CommandContext(ctx, os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), append(args, additional...)...).CombinedOutput()
	}
	if output, err := approve(capture.Revision, report.Version); err == nil {
		t.Fatalf("approval without the delegated behavioral result succeeded: %s", output)
	}
	if output, err := approve(grant.WorkspacePrepareBase, report.Version, "--passed-git-check", "integer-sum"); err == nil {
		t.Fatalf("approval of the wrong revision succeeded: %s", output)
	}
	if output, err := approve(capture.Revision, report.Version-1, "--passed-git-check", "integer-sum"); err == nil {
		t.Fatalf("stale approval succeeded: %s", output)
	}
	if output, err := approve(capture.Revision, report.Version, openEndedFixtureCheckFlags()...); err != nil {
		t.Fatalf("approve fixture review: %v\n%s", err, output)
	}
	if os.Getenv(freshWriterProbe) == freshOpenEndedIntegration {
		return
	}
	verify := func(version int, revision string) (map[string]any, error) {
		var result map[string]any
		err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
			"task_id": capture.TaskID, "expected_version": version, "revision": revision,
		}, &result)
		return result, err
	}
	if result, err := verify(capture.TaskVersion, grant.WorkspacePrepareBase); err == nil {
		t.Fatalf("the attestation unlocked a different revision: %+v", result)
	}
	target, err := db.CommittedArtifactTarget(grant.ProjectID, capture.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	tampered, err := capture.OpenEndedMeasurement()
	if err != nil {
		t.Fatal(err)
	}
	tampered.Files[0].SHA256 = strings.Repeat("a", 64)
	if _, err := db.AcceptCoordinatorOpenEndedCapture(grant, target, tampered, func() error {
		t.Fatal("altered manifest reached Git ref confirmation")
		return nil
	}, false); err == nil {
		t.Fatal("accepted a modified manifest under the old attestation")
	}
	accepted, err := verify(capture.TaskVersion, capture.Revision)
	if err != nil || accepted["state"] != "ACCEPTED" {
		t.Fatalf("could not accept the exact independently reviewed capture: %+v, %v", accepted, err)
	}
	retireDeliveryReviewer(t, ctx, control, review)
	retireDeliveryWriter(t, ctx, db, grant, control, capture)
	completeDeliveryMission(t, ctx, control)
	if replay, err := verify(capture.TaskVersion, capture.Revision); err != nil || store.Marshal(replay) != store.Marshal(accepted) {
		t.Fatalf("direct acceptance replay after cleanup and completion changed its recorded outcome: %+v, %v", replay, err)
	}
	if replay, err := verify(capture.TaskVersion+1, capture.Revision); err == nil {
		t.Fatalf("direct acceptance replay accepted a different handoff version: %+v", replay)
	}
	if replay, err := verify(capture.TaskVersion, grant.WorkspacePrepareBase); err == nil {
		t.Fatalf("direct acceptance replay accepted a different revision: %+v", replay)
	}
	// A retained Git object alone cannot recover changed acceptance evidence.
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	setDigest := func(digest string) {
		t.Helper()
		if _, err := fixture.Exec("UPDATE evidence SET digest=? WHERE id=?", digest, accepted["evidence_id"]); err != nil {
			t.Fatal(err)
		}
	}
	setDigest("sha256:" + strings.Repeat("b", 64))
	if replay, err := verify(capture.TaskVersion, capture.Revision); err == nil {
		t.Fatalf("direct acceptance replay accepted a changed evidence digest: %+v", replay)
	}
	setDigest("sha256:" + capture.SHA256)

	moveRef := func(revision, old string) {
		t.Helper()
		if output, err := exec.CommandContext(ctx, grant.ArtifactGitExecutable, "-C", binding.Manifest.ProjectRoot,
			"update-ref", capture.Ref, revision, old).CombinedOutput(); err != nil {
			t.Fatalf("change disposable capture ref: %v: %s", err, output)
		}
	}
	moveRef(grant.WorkspacePrepareBase, capture.Revision)
	if result, err := verify(capture.TaskVersion, capture.Revision); err == nil {
		t.Fatalf("direct acceptance replay ignored capture ref drift: %+v", result)
	}
	moveRef(capture.Revision, grant.WorkspacePrepareBase)
	if replay, err := verify(capture.TaskVersion, capture.Revision); err != nil || store.Marshal(replay) != store.Marshal(accepted) {
		t.Fatalf("reconciled capture did not recover the original accepted evidence: %+v, %v", replay, err)
	}

	t.Log("Installed anonymous runtime supplied the fresh sessions and terminal turns. Files, report, and protected attestation were disposable fixture inputs.")
}

func checkOpenEndedCalculator(t *testing.T, ctx context.Context, source []byte) {
	t.Helper()
	checkDir := t.TempDir()
	for name, content := range map[string]string{
		"calculator.go":       string(source),
		"independent_test.go": "package calculator\nimport \"testing\"\nfunc TestSum(t *testing.T) { if Add(13, -6) != 7 { t.Fatal(\"wrong sum\") } }\n",
	} {
		if err := os.WriteFile(filepath.Join(checkDir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := exec.CommandContext(ctx, "go", "test", "calculator.go", "independent_test.go")
	check.Dir = checkDir
	check.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOPROXY=off")
	if output, err := check.CombinedOutput(); err != nil {
		t.Fatalf("independent fixture check: %v\n%s", err, output)
	}
}

func checkOpenEndedFixtureWrongClaim(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store,
	grant store.CoordinatorGrant, control *productiveTaskObserver, workspace store.Workspace, assignment core.Assignment, evidence string,
) {
	t.Helper()
	// Inject a wrong worker claim in SQLite before capture, then restore the exact fixture handoff.
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	var original string
	if err := fixture.QueryRow("SELECT digest FROM evidence WHERE id=? AND assignment_id=?", evidence, assignment.ID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	update := func(value string) {
		t.Helper()
		if _, err := fixture.Exec("UPDATE evidence SET digest=? WHERE id=? AND assignment_id=?", value, evidence, assignment.ID); err != nil {
			t.Fatal(err)
		}
	}
	update("sha256:" + strings.Repeat("a", 64))
	defer update(original)
	target, err := db.CommittedArtifactTarget(grant.ProjectID, assignment.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	var rejected store.WorkspaceArtifactCapture
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_capture_artifact", map[string]any{
		"workspace_id": workspace.ID, "task_id": assignment.TaskID, "expected_version": target.Version,
	}, &rejected); err == nil || !strings.Contains(err.Error(), "digest differs from the independently measured files") {
		t.Fatalf("expected independent detection of a wrong worker claim: %+v, %v", rejected, err)
	}
	if _, found, err := db.WorkspaceCandidate(workspace); err != nil || found {
		t.Fatalf("rejected claim left a durable candidate: %t, %v", found, err)
	}
}

func submitOpenEndedFixtureHandoff(t *testing.T, ctx context.Context, grant store.CoordinatorGrant,
	assignment core.Assignment, outbox, turn string,
) map[string]string {
	t.Helper()
	worker, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.WritableCodexProfile, true)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.conn.CloseNow()
	worker.threadID = assignment.SessionID
	args := map[string]string{
		"project_id": grant.ProjectID, "task_id": assignment.TaskID, "assignment_id": assignment.ID, "session_id": assignment.SessionID,
		"generation": fmt.Sprint(assignment.Generation), "outbox_id": outbox, "queued_message_id": turn,
		"payload": "Fixture files after the original anonymous writer turn ended. No model output or approval.",
		"kind":    store.CommittedArtifactGate, "outcome": "UNKNOWN",
	}
	var claim map[string]string
	if err := callProductiveMCP(ctx, worker, "agent_harness", productiveFreshHandoffTool, args, &claim); err != nil ||
		claim["assurance"] != "CLAIM" || claim["evidence_id"] == "" {
		t.Fatalf("installed worker MCP did not record a digest-free claim: %+v, %v", claim, err)
	}
	var replay map[string]string
	if err := callProductiveMCP(ctx, worker, "agent_harness", productiveFreshHandoffTool, args, &replay); err != nil ||
		replay["evidence_id"] != claim["evidence_id"] {
		t.Fatalf("digest-free handoff replay changed the evidence: %+v, %v", replay, err)
	}
	return claim
}
