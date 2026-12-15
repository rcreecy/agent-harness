//go:build windows

package activation

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"

	"golang.org/x/sys/windows"
)

const attendedCalculatorSource = "package calculator\n\nfunc Add(a, b int) int { return a + b }\n"

const attendedCalculatorReviewObjective = "Review calculator.go in the pinned snapshot. Use Get-Content or Get-FileHash to check Add and cite the digest. Do not run builds, tests, Git, or writes. If blocked, report it without requesting command approval."
const attendedOpenEndedObjective = "Writer: use apply_patch to implement signed Add and Sum in the five scoped files. Sum returns zero for empty or nil. Write tests and a usage example. Do not run shell commands, builds or tests. Hand off without a digest. Reviewers: use Get-Content and Get-FileHash on the pinned snapshot. Report findings and untested checks. Do not request command approval."
const attendedOpenEndedReviewObjective = "Inspect the measured five-file calculator snapshot with read-only file reads. Review signed addition, signed and empty batch results, tests and the usage example. Report findings and untested behavior. Do not request command approval."

func attendedCalculatorObjective(path, content string) string {
	return fmt.Sprintf("Writer: create %s with exact bytes %q and hand off the pinned SHA-256 prefixed with sha256:. Reviewer: %s", path, content, attendedCalculatorReviewObjective)
}

func TestAttendedCalculatorObjectivesFitAdmission(t *testing.T) {
	for _, objective := range []string{attendedCalculatorObjective("calculator.go", attendedCalculatorSource), attendedCalculatorReviewObjective,
		attendedOpenEndedObjective, attendedOpenEndedReviewObjective} {
		if len(objective) > 400 {
			t.Fatalf("attended calculator objective has %d bytes; admission allows 400", len(objective))
		}
	}
}

func TestAttendedOpenEndedGateRetainsMeasuredScope(t *testing.T) {
	lab := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	report := store.NativeReviewArtifact{SnapshotRevision: "fixture-revision", EvidenceID: "fixture-review",
		SnapshotCapture: &store.DirectiveSnapshotCapture{
			OpenEndedScope:       `{"checks":[{"id":"integer-sum","requirement":"Verify signed addition."}]}`,
			OpenEndedMeasurement: `{"revision":"fixture-revision","files":[{"path":"calculator.go","sha256":"fixture-digest"}]}`,
		}}
	publishAttendedOperatorGate(t, ctx, lab, CoordinatorBinding{}, store.CoordinatorGrant{}, report, nil)
	files, err := filepath.Glob(filepath.Join(lab, "operator-gate-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("find open-ended gate: %v, %v", files, err)
	}
	body, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var gate struct {
		Scope       json.RawMessage `json:"open_ended_scope"`
		Measurement json.RawMessage `json:"open_ended_measurement"`
		Integration json.RawMessage `json:"integration"`
	}
	if err := json.Unmarshal(body, &gate); err != nil || string(gate.Scope) != report.SnapshotCapture.OpenEndedScope ||
		string(gate.Measurement) != report.SnapshotCapture.OpenEndedMeasurement || len(gate.Integration) != 0 {
		t.Fatalf("direct operator gate changed its scope, measurement or route: %s, %v", body, err)
	}
}

func settleProductiveCaptureReview(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun, lab, appData string,
) store.NativeReviewArtifact {
	t.Helper()
	deadline, ok := ctx.Deadline()
	thread, turn := review.Assignment.SessionID, review.TurnID
	if !ok || len(turn) < 8 {
		t.Fatal("productive review requires an exact live turn and trial deadline")
	}
	allowTerminal := productiveDirectFreshWriter(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial))
	title := "Agent Harness calculator review " + turn[len(turn)-8:]
	var terminal windows.Handle
	var approvedRequest string
	var announced bool
	for {
		seen, err := nativecontrol.InspectProfileTurn(ctx, grant.NativeSocket, review.Workspace.Directory, grant.SnapshotReviewerProfile, thread)
		if err != nil {
			t.Fatal(err)
		}
		if seen.State == nativecontrol.Observed && seen.Turn != nil && seen.Turn.ID != turn {
			t.Fatal("productive review observed a different turn")
		}
		if seen.WaitConfirmed {
			if seen.Thread == nil || seen.Turn == nil || seen.Turn.ID != turn || !slices.Contains(seen.Thread.ActiveFlags, "waitingOnApproval") {
				t.Fatal("productive review is waiting on a different interaction")
			}
			if !allowTerminal {
				t.Fatalf("headless reviewer stopped on a native approval wait on the original turn %s", turn)
			}
			if terminal == 0 {
				approvedRequest, err = observeFreshApproval(ctx, grant, review.Workspace, thread, turn, core.RoleReviewer)
				if err != nil || approvedRequest != productiveFreshHandoffTool {
					t.Fatalf("attended review requires its exact native handoff approval: %q, %v", approvedRequest, err)
				}
				remaining := time.Until(deadline)
				if remaining <= 0 {
					t.Fatal("attended reviewer approval expired before terminal start")
				}
				var closeTerminal func()
				terminal, closeTerminal = openDirectWorkerTerminal(t, ctx, grant.CodexExecutable, grant.NativeSocket,
					review.Workspace.Directory, grant.SnapshotReviewerProfile, appData, t.TempDir(), thread,
					strconv.FormatInt(remaining.Milliseconds(), 10), title,
					"Review the disposable fresh reviewer's native handoff request. Use the native prompt if you authorize it. Leave chat input empty.",
					filepath.Dir(lab))
				defer closeTerminal()
			} else {
				if state, err := windows.WaitForSingleObject(terminal, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
					t.Fatal("official reviewer terminal exited while native approval was pending")
				}
				if !announced {
					if marker := freshHandoffApprovalMarker("HARNESS_FRESH_REVIEWER_APPROVAL_WAIT", time.Now(), deadline,
						seen, thread, turn, title, approvedRequest); marker != "" {
						fmt.Println(marker)
						announced = true
					}
				}
			}
		}
		if seen.State == nativecontrol.Observed && seen.Turn != nil && seen.Turn.Status != "inProgress" {
			if seen.Turn.Status != "completed" || seen.Goal != nil {
				t.Fatalf("productive reviewer did not complete its original goal-free turn: %s", seen.Turn.Status)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("productive reviewer handoff expired on thread %s turn %s with no trusted terminal completion", thread, turn)
		case <-time.After(250 * time.Millisecond):
		}
	}

	reports, truncated, err := db.CoordinatorPendingNativeReviews(grant)
	if err != nil || truncated {
		t.Fatalf("could not discover the exact productive review report: %v", err)
	}
	var evidence string
	for _, report := range reports {
		if report.TaskID == review.Assignment.TaskID {
			if evidence != "" {
				t.Fatal("multiple reports claimed the productive review task")
			}
			evidence = report.EvidenceID
		}
	}
	if evidence == "" {
		t.Fatal("the terminal reviewer left no durable handoff report")
	}
	report, err := db.CoordinatorNativeReviewArtifact(grant, review.Assignment.TaskID, evidence)
	if err != nil || report.AssignmentID != review.Assignment.ID || report.Generation != review.Assignment.Generation ||
		report.WorkerSessionID != thread || report.SnapshotWorkspaceID != review.Workspace.ID || report.SnapshotRevision != capture.Revision ||
		report.SnapshotCapture == nil || report.SnapshotCapture.SHA256 != capture.SHA256 {
		t.Fatalf("productive report did not bind the exact assignment and captured revision: %v", err)
	}
	method := "coordinator_settle_capture_review"
	if report.ClaimOutcome == "FAIL" {
		method = "coordinator_settle_failed_capture_review"
	}
	var receipt map[string]string
	if err := callProductiveCoordinator(ctx, control, method, map[string]string{
		"reservation_id": review.ReservationID, "evidence_id": evidence,
	}, &receipt); err != nil || receipt["settled_turn_id"] != turn {
		t.Fatalf("could not settle the exact productive reviewer report: %+v, %v", receipt, err)
	}
	if allowTerminal {
		fmt.Printf("HARNESS_ATTENDED_REVIEW_REPORT thread=%s turn=%s revision=%s evidence=%s report_sha256=%s outcome=%s decision=%s\n",
			thread, turn, capture.Revision, evidence, report.SHA256, report.ClaimOutcome, report.DecisionState)
	} else {
		t.Logf("headless capture review report at %s, evidence %s, SHA-256 %s, claim %s, decision %s",
			capture.Revision, evidence, report.SHA256, report.ClaimOutcome, report.DecisionState)
	}
	if report.ClaimOutcome != "PASS" {
		t.Fatal("the productive reviewer rejected the exact candidate")
	}
	return report
}

const attendedDeliveryTarget = "refs/heads/agent-harness/attended-calculator"

func createAttendedIntegrationTarget(t *testing.T, ctx context.Context, git, root, base string) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, git, "-C", root, "update-ref", "--no-deref",
		attendedDeliveryTarget, base, strings.Repeat("0", len(base))).CombinedOutput(); err != nil {
		t.Fatalf("cannot initialize the dedicated disposable integration ref: %v\n%s", err, output)
	}
}

func finishAttendedDelivery(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun, report store.NativeReviewArtifact,
	validatorTask, lab, appData string,
) {
	t.Helper()
	var prepared struct{ Candidate store.IntegrationCandidate }
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_prepare", map[string]string{
		"request_id": "attended-calculator-integration", "left_workspace_id": capture.WorkspaceID, "target_revision": grant.WorkspacePrepareBase,
	}, &prepared); err != nil || prepared.Candidate.State != "READY" || prepared.Candidate.Revision != capture.Revision ||
		prepared.Candidate.LeftRevision != capture.Revision || prepared.Candidate.TargetRef != attendedDeliveryTarget {
		t.Fatalf("attended calculator requires exact fast-forward preparation from the reviewed capture: %+v, %v", prepared, err)
	}
	candidate := prepared.Candidate
	publishAttendedOperatorGate(t, ctx, lab, binding, grant, report, &candidate)
	awaitAttendedOperatorGate(t, ctx, func() (bool, error) {
		approved, err := attendedReviewAccepted(db, grant, report)
		if err != nil {
			return false, err
		}
		current, found, err := db.IntegrationCandidate(grant.ProjectID, candidate.ID)
		if err != nil || !found {
			return false, fmt.Errorf("attended integration candidate readback unavailable: %v", err)
		}
		return attendedPromotionReady(candidate, current, report.EvidenceID, approved)
	})
	var integrated store.IntegrationAcceptance
	if err := callProductiveCoordinator(ctx, control, "coordinator_integration_accept", map[string]string{
		"candidate_id": candidate.ID, "candidate_revision": candidate.Revision,
	}, &integrated); err != nil || integrated.CandidateID != candidate.ID || integrated.Revision != candidate.Revision ||
		integrated.VerificationEvidence != report.EvidenceID || integrated.LeftEvidence == "" {
		t.Fatalf("attended acceptance lost the protected integration evidence: %+v, %v", integrated, err)
	}
	t.Logf("accepted attended calculator revision %s with artifact evidence %s and review evidence %s",
		integrated.Revision, integrated.LeftEvidence, integrated.VerificationEvidence)
	finishAttendedSuccessor(t, ctx, binding, db, grant, control, capture, review, integrated.Revision, integrated.LeftEvidence, validatorTask, lab, appData)
}

func finishAttendedOpenEndedDelivery(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun, report store.NativeReviewArtifact,
	validatorTask, lab, appData string,
) {
	t.Helper()
	if report.SnapshotCapture == nil || report.SnapshotCapture.OpenEndedScope != capture.ScopeJSON ||
		report.SnapshotCapture.OpenEndedMeasurement != capture.MeasurementJSON {
		t.Fatal("attended open-ended review lost the exact measured scope")
	}
	publishAttendedOperatorGate(t, ctx, lab, binding, grant, report, nil)
	awaitAttendedOperatorGate(t, ctx, func() (bool, error) {
		return attendedReviewAccepted(db, grant, report)
	})
	var result struct {
		Revision string `json:"revision"`
		Evidence string `json:"evidence_id"`
		State    string `json:"state"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_verify_artifact", map[string]any{
		"task_id": capture.TaskID, "expected_version": capture.TaskVersion, "revision": capture.Revision,
	}, &result); err != nil || result.Revision != capture.Revision || result.Evidence == "" || result.State != core.Accepted {
		t.Fatalf("attended open-ended artifact acceptance lost its exact source: %+v, %v", result, err)
	}
	t.Logf("accepted attended open-ended calculator revision %s with artifact evidence %s", result.Revision, result.Evidence)
	finishAttendedSuccessor(t, ctx, binding, db, grant, control, capture, review, result.Revision, result.Evidence, validatorTask, lab, appData)
}

func finishAttendedSuccessor(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun,
	revision, evidence, validatorTask, lab, appData string,
) {
	t.Helper()
	retireDeliveryReviewer(t, ctx, control, review)
	writer := retireDeliveryWriter(t, ctx, db, grant, control, capture)
	validator := launchDeliveryValidator(t, ctx, control, capture, revision, validatorTask, review.Assignment.SessionID, writer)
	validatorReport := settleProductiveCaptureReview(t, ctx, db, grant, control, capture, validator, lab, appData)
	publishAttendedOperatorGate(t, ctx, lab, binding, grant, validatorReport, nil)
	awaitAttendedOperatorGate(t, ctx, func() (bool, error) {
		return attendedReviewAccepted(db, grant, validatorReport)
	})
	retireDeliveryReviewer(t, ctx, control, validator)
	completeDeliveryMission(t, ctx, control)
	fmt.Printf("HARNESS_ATTENDED_DELIVERY_COMPLETED revision=%s artifact_evidence=%s validator_evidence=%s\n",
		revision, evidence, validatorReport.EvidenceID)
}

func attendedPromotionReady(expected, observed store.IntegrationCandidate, evidence string, approved bool) (bool, error) {
	if observed.ID != expected.ID || observed.ProjectID != expected.ProjectID || observed.MissionID != expected.MissionID ||
		observed.Revision != expected.Revision || observed.TargetRevision != expected.TargetRevision || observed.TargetRef != expected.TargetRef ||
		observed.LeftWorkspace != expected.LeftWorkspace || observed.LeftRevision != expected.LeftRevision || observed.RightWorkspace != "" {
		return false, fmt.Errorf("attended integration candidate binding changed")
	}
	switch observed.State {
	case "READY":
		return false, nil
	case "VERIFIED", "PROMOTING", "PROMOTED":
		if observed.Evidence != evidence {
			return false, fmt.Errorf("attended integration verification references a different review report")
		}
		return approved && observed.State == "PROMOTED", nil
	default:
		return false, fmt.Errorf("attended integration candidate reached %s", observed.State)
	}
}

func publishAttendedOperatorGate(t *testing.T, ctx context.Context, lab string, binding CoordinatorBinding, grant store.CoordinatorGrant,
	report store.NativeReviewArtifact, candidate *store.IntegrationCandidate,
) {
	t.Helper()
	deadline, _ := ctx.Deadline()
	args := map[string]any{
		"project_root": binding.Manifest.ProjectRoot, "git": grant.ArtifactGitExecutable,
		"local_app_data": os.Getenv("LOCALAPPDATA"),
		"task_id":        report.TaskID, "expected_version": report.Version, "evidence_id": report.EvidenceID,
		"revision": report.SnapshotRevision, "report_sha256": report.SHA256, "review_worker": report.WorkerSessionID,
		"review_text": report.Text,
		"expires_at":  deadline.UTC().Format(time.RFC3339Nano), "deadline_unix_ms": deadline.UnixMilli(),
	}
	if candidate != nil {
		args["integration"] = candidate
	}
	if capture := report.SnapshotCapture; capture != nil && capture.OpenEndedScope != "" {
		args["open_ended_scope"] = json.RawMessage(capture.OpenEndedScope)
		args["open_ended_measurement"] = json.RawMessage(capture.OpenEndedMeasurement)
	}
	card, err := os.CreateTemp(lab, "operator-gate-*.json")
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := card.WriteString(store.Marshal(args))
	if err := card.Close(); writeErr != nil || err != nil {
		t.Fatalf("write the exact operator gate: %v, %v", writeErr, err)
	}
	fmt.Printf("HARNESS_ATTENDED_OPERATOR_GATE %s\n", store.Marshal(map[string]any{
		"path": card.Name(), "expires_at": deadline.UTC().Format(time.RFC3339Nano), "deadline_unix_ms": deadline.UnixMilli(),
	}))
}

func attendedReviewAccepted(db *store.Store, grant store.CoordinatorGrant, report store.NativeReviewArtifact) (bool, error) {
	current, err := db.CoordinatorNativeReviewArtifact(grant, report.TaskID, report.EvidenceID)
	if err != nil {
		return false, err
	}
	if current.AssignmentID != report.AssignmentID || current.Generation != report.Generation || current.EvidenceID != report.EvidenceID ||
		current.SHA256 != report.SHA256 || current.SnapshotRevision != report.SnapshotRevision {
		return false, fmt.Errorf("the attended review report changed during the operator gate")
	}
	switch current.DecisionState {
	case "AWAITING_OPERATOR_ATTESTATION":
		return false, nil
	case "ACCEPTANCE_RECORDED":
		if current.AttestedRevision == report.SnapshotRevision {
			return true, nil
		}
	}
	return false, fmt.Errorf("attended operator returned an unexpected review disposition %s", current.DecisionState)
}

func awaitAttendedOperatorGate(t *testing.T, ctx context.Context, observe func() (bool, error)) {
	t.Helper()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("the attended trial expired with protected operator disposition unconfirmed")
		case <-tick.C:
			ready, err := observe()
			if err != nil {
				t.Fatal(err)
			}
			if ready && ctx.Err() == nil {
				return
			}
		}
	}
}

func TestAttendedPromotionRequiresExactHumanDispositions(t *testing.T) {
	expected := store.IntegrationCandidate{
		ID: "candidate", ProjectID: "project", MissionID: "mission", TargetRef: attendedDeliveryTarget,
		TargetRevision: "base", Revision: "accepted", LeftWorkspace: "worktree", LeftRevision: "accepted", State: "READY",
	}
	for _, state := range []string{"READY", "VERIFIED", "PROMOTING", "PROMOTED"} {
		for _, approved := range []bool{false, true} {
			actual := expected
			actual.State = state
			actual.Evidence = "exact-review"
			if ready, err := attendedPromotionReady(expected, actual, "exact-review", approved); err != nil ||
				ready != (approved && state == "PROMOTED") {
				t.Fatalf("unexpected readiness for %s with approval %t: %t, %v", state, approved, ready, err)
			}
		}
	}
	altered := expected
	altered.State, altered.Evidence = "PROMOTED", "different-review"
	if ready, err := attendedPromotionReady(expected, altered, "exact-review", true); err == nil || ready {
		t.Fatal("the wrong review evidence opened the attended acceptance gate")
	}
	altered.Evidence, altered.TargetRevision = "exact-review", "changed-base"
	if ready, err := attendedPromotionReady(expected, altered, "exact-review", true); err == nil || ready {
		t.Fatal("a changed base opened the attended acceptance gate")
	}
}

func TestAttendedOperatorGateRetainsExactReportAndDeadline(t *testing.T) {
	lab := t.TempDir()
	report := store.NativeReviewArtifact{EvidenceID: "review-evidence", Text: "Exact report with Unicode \u00e9 and \u001b."}
	deadline := time.Now().Add(time.Minute).Truncate(time.Millisecond)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	publishAttendedOperatorGate(t, ctx, lab, CoordinatorBinding{}, store.CoordinatorGrant{}, report, nil)
	files, err := filepath.Glob(filepath.Join(lab, "operator-gate-*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("expected a single disposable operator gate: %v, %v", files, err)
	}
	body, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Text     string `json:"review_text"`
		Evidence string `json:"evidence_id"`
		Deadline int64  `json:"deadline_unix_ms"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Text != report.Text ||
		payload.Evidence != report.EvidenceID || payload.Deadline != deadline.UnixMilli() {
		t.Fatalf("operator gate changed its deadline or review identity: %+v, %v", payload, err)
	}
}
