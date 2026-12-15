//go:build windows

package activation

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"

	"golang.org/x/sys/windows"
)

func settleAttendedCaptureReview(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, capture store.WorkspaceArtifactCapture, review captureReviewRun, lab, appData string,
) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	thread, turn := review.Assignment.SessionID, review.TurnID
	if !ok || len(turn) < 8 {
		t.Fatal("attended review requires an exact live turn and trial deadline")
	}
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
			t.Fatal("attended review observed a different turn")
		}
		if seen.WaitConfirmed {
			if seen.Thread == nil || seen.Turn == nil || seen.Turn.ID != turn || !slices.Contains(seen.Thread.ActiveFlags, "waitingOnApproval") {
				t.Fatal("attended review is waiting on a different interaction")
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
				t.Fatalf("attended reviewer did not complete its original goal-free turn: %s", seen.Turn.Status)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("attended reviewer handoff expired on thread %s turn %s with no trusted terminal completion", thread, turn)
		case <-time.After(250 * time.Millisecond):
		}
	}

	reports, truncated, err := db.CoordinatorPendingNativeReviews(grant)
	if err != nil || truncated {
		t.Fatalf("could not discover the exact attended review report: %v", err)
	}
	var evidence string
	for _, report := range reports {
		if report.TaskID == review.Assignment.TaskID {
			if evidence != "" {
				t.Fatal("multiple reports claimed the attended review task")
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
		t.Fatalf("attended report did not bind the exact assignment and captured revision: %v", err)
	}
	method := "coordinator_settle_capture_review"
	if report.ClaimOutcome == "FAIL" {
		method = "coordinator_settle_failed_capture_review"
	}
	var receipt map[string]string
	if err := callProductiveCoordinator(ctx, control, method, map[string]string{
		"reservation_id": review.ReservationID, "evidence_id": evidence,
	}, &receipt); err != nil || receipt["settled_turn_id"] != turn {
		t.Fatalf("could not settle the exact attended reviewer report: %+v, %v", receipt, err)
	}
	fmt.Printf("HARNESS_ATTENDED_REVIEW_REPORT thread=%s turn=%s revision=%s evidence=%s report_sha256=%s outcome=%s decision=%s\n",
		thread, turn, capture.Revision, evidence, report.SHA256, report.ClaimOutcome, report.DecisionState)
	if report.ClaimOutcome != "PASS" {
		t.Fatal("the attended reviewer rejected the exact candidate")
	}
}
