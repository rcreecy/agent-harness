package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

const fixtureInterruptTurn = "a2345678-abcd-7abc-8abc-123456789abc"
const fixtureSecondInterruptTurn = "b2345678-abcd-7abc-8abc-123456789abc"

func TestCoordinatorInterruptWriterRequiresOptInFenceAndAssignment(t *testing.T) {
	f := newWorkerHoldFixture(t)
	opted := f.grant
	opted.MaxConcurrency = 1
	opted.AllowWriterInterrupt = true
	opted.WritableCodexProfile = filepath.Join(t.TempDir(), "profile")
	f.grant = issueNativeWorkerFixture(t, f.db, opted)
	reviewer := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	writer := f.provision(t, "writer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	calls := 0
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		return observedInterrupt(thread, turn), nil
	}
	approved := func() error { return nil }
	for _, reservation := range []string{writer.ID, reviewer.ID, writer.NativeSessionID} {
		if _, err := f.db.CoordinatorInterruptWriter(f.grant, reservation, fixtureInterruptTurn, "denied", approved, interrupt); err == nil || calls != 0 {
			t.Fatalf("unassigned or out-of-scope writer reached native adapter: %v", err)
		}
	}
	task, err := f.db.CoordinatorAdmitTask(f.grant, "obtain-writer", "Produce a fixture", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(f.grant, task.ID, writer.NativeSessionID, task.Version, "claim")
	if err != nil {
		t.Fatal(err)
	}
	unapproved := f.grant
	unapproved.AllowWriterInterrupt = false
	if _, err := f.db.CoordinatorInterruptWriter(unapproved, writer.ID, fixtureInterruptTurn, "denied", approved, interrupt); err == nil || calls != 0 {
		t.Fatalf("unapproved writer interruption reached native adapter: %v", err)
	}
	if _, err := f.db.db.Exec(`DELETE FROM writable_worker_fences WHERE project_id=?`, f.grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorInterruptWriter(f.grant, writer.ID, fixtureInterruptTurn, "denied", approved, interrupt); err == nil || calls != 0 {
		t.Fatalf("writer without checkout fence reached native adapter: %v", err)
	}
	if _, err := f.db.db.Exec(`INSERT INTO writable_worker_fences(project_id,reservation_id) VALUES(?,?)`, f.grant.ProjectID, writer.ID); err != nil {
		t.Fatal(err)
	}
	result, err := f.db.CoordinatorInterruptWriter(f.grant, writer.ID, fixtureInterruptTurn, "authorized", approved, interrupt)
	if err != nil || result.State != "OBSERVED" || result.ProvisionID != writer.ID || calls != 1 {
		t.Fatalf("authorized writer interruption: %+v, %v, calls=%d", result, err, calls)
	}
	f.reopen(t)
	replay, err := f.db.CoordinatorInterruptWriter(f.grant, writer.ID, fixtureInterruptTurn, "authorized", approved, interrupt)
	if err != nil || !replay.Replayed || replay.State != result.State || calls != 1 {
		t.Fatalf("interruption replay: %+v, %v, calls=%d", replay, err, calls)
	}
	if state, err := f.db.AssignmentTaskState(f.grant.ProjectID, a); err != nil || state != core.Assigned {
		t.Fatalf("writer interruption changed assignment: %v, %v", state, err)
	}
	original := f.grant
	if err := f.db.EnrollSessionForProject("replacement", original.ProjectID); err != nil {
		t.Fatal(err)
	}
	replacement, err := f.db.IssueCoordinatorGrant(original.ProjectID, original.MissionID, "replacement", original.Version, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.db.CoordinatorInterruptions(original); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("stale coordinator received interruption context: %v", err)
	}
	items, more, err := f.db.CoordinatorInterruptions(replacement)
	if err != nil || more || len(items) != 1 {
		t.Fatalf("replacement did not reconstruct interruption: %+v, %v, %v", items, more, err)
	}
	item := items[0]
	if item.ReservationID != writer.ID || item.TurnID != fixtureInterruptTurn || item.State != "OBSERVED" ||
		item.CurrentAssignment == nil || item.CurrentAssignment.AssignmentID != a.ID || item.CurrentAssignment.TaskState != core.Assigned ||
		item.CurrentAssignment.DeliveryState != "PENDING" {
		t.Fatalf("replacement readback had incorrect ownership or delivery: %+v, assignment=%+v", item, item.CurrentAssignment)
	}
}

func TestCoordinatorInterruptReviewerRequiresExactCurrentOptIn(t *testing.T) {
	f := newWorkerHoldFixture(t)
	ordinary := f.grant
	old := f.provision(t, "old-reviewer", workerFixtureUUID, core.RoleReviewer)
	approved := func() error { return nil }
	calls := 0
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		return nativecontrol.InterruptResult{State: nativecontrol.Unknown, Attempted: true, ThreadID: thread, TurnID: turn}, nil
	}
	forged := ordinary
	forged.AllowReviewerInterrupt = true
	for _, grant := range []CoordinatorGrant{ordinary, forged} {
		if _, err := f.db.CoordinatorInterruptReviewer(grant, old.ID, fixtureInterruptTurn, "denied", approved, interrupt); err == nil || calls != 0 {
			t.Fatalf("unapproved grant reached the native adapter: %v", err)
		}
	}
	grant := issueNativeWorkerFixture(t, f.db, forged)
	f.grant = grant
	reviewer := f.provision(t, "reviewer", "c2345678-abcd-7abc-8abc-123456789abc", core.RoleReviewer)
	peer := f.provision(t, "implementation", "d2345678-abcd-7abc-8abc-123456789abc", core.RoleImplementation)
	for _, id := range []string{old.ID, peer.ID, reviewer.NativeSessionID} {
		if _, err := f.db.CoordinatorInterruptReviewer(grant, id, fixtureInterruptTurn, "denied", approved, interrupt); err == nil || calls != 0 {
			t.Fatalf("out-of-scope reservation reached the native adapter: %v", err)
		}
	}
	displaced := errors.New("coordinator enrollment changed")
	if _, err := f.db.CoordinatorInterruptReviewer(grant, reviewer.ID, fixtureInterruptTurn, "selected",
		func() error { return displaced }, interrupt); !errors.Is(err, displaced) || calls != 0 {
		t.Fatalf("displaced enrollment reached the native adapter: %v", err)
	}
	first, err := f.db.CoordinatorInterruptReviewer(grant, reviewer.ID, fixtureInterruptTurn, "selected", approved, interrupt)
	if err != nil || first.State != "UNKNOWN" || first.ProvisionID != reviewer.ID || first.SessionID != reviewer.NativeSessionID ||
		first.AuthoritySource != "operator_delegated_workspace" || calls != 1 {
		t.Fatalf("unexpected scoped result: %+v, %v, calls=%d", first, err, calls)
	}
	f.reopen(t)
	replay, err := f.db.CoordinatorInterruptReviewer(grant, reviewer.ID, fixtureInterruptTurn, "selected", approved, interrupt)
	if err != nil || !replay.Replayed || replay.State != first.State || replay.AuthoritySource != first.AuthoritySource || calls != 1 {
		t.Fatalf("unexpected replay: %+v, %v, calls=%d", replay, err, calls)
	}
	if _, err := f.db.CoordinatorInterruptReviewer(grant, reviewer.ID, fixtureSecondInterruptTurn, "new-turn", approved, interrupt); err == nil || calls != 1 {
		t.Fatalf("unresolved effect allowed another interruption: %v, calls=%d", err, calls)
	}
	if _, err := f.db.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorInterruptReviewer(grant, reviewer.ID, fixtureInterruptTurn, "selected", approved, interrupt); !errors.Is(err, core.ErrStaleVersion) || calls != 1 {
		t.Fatalf("revoked grant retained access: %v, calls=%d", err, calls)
	}
}

func TestNativeInterruptReservesExactTurnAndNeverReleasesAssignment(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant, project := f.grant, f.grant.ProjectID
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	task := f.admitReview(t, "review")
	a, _, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, worker.NativeSessionID, task.Version, "work")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	const request = "interrupt-exact-turn"
	calls := 0
	interrupt := func(socket, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		if socket != grant.NativeSocket || thread != worker.NativeSessionID || turn != fixtureInterruptTurn {
			t.Fatalf("native adapter received wrong scope: %q %q %q", socket, thread, turn)
		}
		var response string
		var pending bool
		if err := f.db.db.QueryRow(`SELECT response,state='PENDING' AND permit_retry=0 AND disposition IS NULL FROM native_turn_interrupts
			WHERE project_id=? AND mission_id=? AND request_id=? AND session_id=? AND turn_id=?`,
			project, grant.MissionID, request, thread, turn).
			Scan(&response, &pending); err != nil || !pending || !strings.Contains(response, `"state":"PENDING"`) {
			t.Fatalf("adapter ran before its durable reservation: %q/%v, %v", response, pending, err)
		}
		return observedInterrupt(thread, turn), nil
	}
	first, err := f.db.InterruptNativeTurn(grant, request, worker.NativeSessionID, strings.ToUpper(fixtureInterruptTurn), interrupt)
	if err != nil || first.Replayed || first.State != string(nativecontrol.Observed) || first.ProvisionID != worker.ID ||
		first.Observation == nil || first.Observation.TurnStatus != "interrupted" || calls != 1 {
		t.Fatalf("interrupt = %+v, %v, calls=%d", first, err, calls)
	}
	if state, err := f.db.AssignmentTaskState(project, a); err != nil || state != core.Assigned {
		t.Fatalf("native interruption altered ownership: %s, %v", state, err)
	}
	if mode, err := f.db.RuntimeDispatchMode(); err != nil || mode != "PAUSED" {
		t.Fatalf("native interruption altered dispatch state: %s, %v", mode, err)
	}
	f.reopen(t)
	if replay, err := f.db.InterruptNativeTurn(grant, request, worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil || !replay.Replayed || replay.State != first.State || calls != 1 {
		t.Fatalf("restart replay = %+v, %v, calls=%d", replay, err, calls)
	}
	if _, err := f.db.InterruptNativeTurn(grant, request, worker.NativeSessionID, fixtureSecondInterruptTurn, interrupt); err == nil || calls != 1 {
		t.Fatalf("changed request target reached the adapter: %v, calls=%d", err, calls)
	}
	if _, err := f.db.InterruptNativeTurn(grant, "new-request", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 1 {
		t.Fatalf("different request repeated an interrupted turn: %v, calls=%d", err, calls)
	}
	replacement := issueNativeWorkerFixture(t, f.db, grant)
	if _, err := f.db.InterruptNativeTurn(grant, request, worker.NativeSessionID, fixtureInterruptTurn, interrupt); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant retained access: %v", err)
	}
	if replay, err := f.db.InterruptNativeTurn(replacement, request, worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil || !replay.Replayed || replay.GrantVersion != grant.Version || calls != 1 {
		t.Fatalf("replacement-scoped readback = %+v, %v, calls=%d", replay, err, calls)
	}
	// Re-create the exact enrollment under the replacement binding to exercise
	// the turn marker independently of the changed provision generation.
	if _, err := f.db.db.Exec(`UPDATE native_worker_provisions SET grant_version=? WHERE id=?`, replacement.Version, worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InterruptNativeTurn(replacement, "replacement-request", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 1 {
		t.Fatalf("grant rotation repeated an interrupted turn: %v, calls=%d", err, calls)
	}
	var reserved, finished int
	if err := f.db.db.QueryRow(`SELECT count(CASE WHEN kind='NATIVE_TURN_INTERRUPT_RESERVED' THEN 1 END),
		count(CASE WHEN kind='NATIVE_TURN_INTERRUPT_FINISHED' THEN 1 END) FROM events`).Scan(&reserved, &finished); err != nil || reserved != 1 || finished != 1 {
		t.Fatalf("interrupt audit counts = %d/%d, %v", reserved, finished, err)
	}
}

func TestNativeInterruptRejectsUnboundIdentityAndUnresolvedGoal(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant, project := f.grant, f.grant.ProjectID
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	const manual = "34567812-abcd-7abc-8abc-123456789abc"
	if err := f.db.EnrollSessionForProjectRole(manual, project, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	calls := 0
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		return observedInterrupt(thread, turn), nil
	}
	for _, ids := range [][2]string{{manual, fixtureInterruptTurn}, {"invented", fixtureInterruptTurn}, {worker.NativeSessionID, "latest"}, {worker.NativeSessionID, "00000000-0000-0000-0000-000000000000"}} {
		if _, err := f.db.InterruptNativeTurn(grant, "interrupt", ids[0], ids[1], interrupt); err == nil || calls != 0 {
			t.Fatalf("invalid identity reached interrupt: %v, calls=%d", err, calls)
		}
	}
	if _, err := f.db.PauseNativeGoal(grant, "possible-goal-edit", worker.NativeSessionID, "", 0,
		func(_, thread, _ string, _ int64) (nativecontrol.GoalEditResult, error) {
			return nativecontrol.GoalEditResult{State: nativecontrol.Unknown, Attempted: true, ThreadID: thread}, nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InterruptNativeTurn(grant, "interrupt", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil ||
		!strings.Contains(err.Error(), "unresolved Goal edit") || calls != 0 {
		t.Fatalf("unresolved Goal edit did not hold interruption: %v, calls=%d", err, calls)
	}
	if _, err := f.db.ReconcileNativeGoal(project, grant.MissionID, worker.NativeSessionID, "possible-goal-edit", "fixture disposition"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RetireSession(project, worker.NativeSessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InterruptNativeTurn(grant, "interrupt", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 0 {
		t.Fatalf("retired worker reached interruption: %v, calls=%d", err, calls)
	}
}

func TestNativeInterruptDefinitePreflightDeclineAllowsNewExplicitRequest(t *testing.T) {
	for _, decline := range []nativecontrol.InterruptResult{
		{State: nativecontrol.Mismatch, Reason: "interrupt_requires_paused_or_absent_goal"},
		{State: nativecontrol.Unknown, Reason: "control_socket_unavailable"},
		{State: nativecontrol.Mismatch, Reason: "workspace_write_paths_unavailable"},
		{State: nativecontrol.Mismatch, Reason: "workspace_write_profile_mismatch"},
	} {
		t.Run(decline.Reason, func(t *testing.T) {
			f := newWorkerHoldFixture(t)
			worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
			calls := 0
			interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
				calls++
				if calls == 1 {
					decline.ThreadID, decline.TurnID = thread, turn
					return decline, nil
				}
				return observedInterrupt(thread, turn), nil
			}
			first, err := f.db.InterruptNativeTurn(f.grant, "declined", worker.NativeSessionID, fixtureInterruptTurn, interrupt)
			if err != nil || first.Replayed || !first.PreflightDeclined || first.State != string(decline.State) || calls != 1 {
				t.Fatalf("preflight decline = %+v, %v, calls=%d", first, err, calls)
			}
			f.reopen(t)
			if replay, err := f.db.InterruptNativeTurn(f.grant, "declined", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil || !replay.Replayed || !replay.PreflightDeclined || calls != 1 {
				t.Fatalf("old request replayed the adapter: %+v, %v, calls=%d", replay, err, calls)
			}
			if second, err := f.db.InterruptNativeTurn(f.grant, "explicit-retry", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil || second.Replayed || second.PreflightDeclined || second.State != string(nativecontrol.Observed) || calls != 2 {
				t.Fatalf("new explicit request after verified no-write = %+v, %v, calls=%d", second, err, calls)
			}
			if replay, err := f.db.InterruptNativeTurn(f.grant, "declined", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil || !replay.Replayed || replay.State != string(decline.State) || calls != 2 {
				t.Fatalf("retry overwrote original disposition: %+v, %v, calls=%d", replay, err, calls)
			}
			if _, err := f.db.InterruptNativeTurn(f.grant, "third-request", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 2 {
				t.Fatalf("sent interruption did not reserve the turn: %v, calls=%d", err, calls)
			}
		})
	}
}

func TestNativeInterruptDoesNotReleaseTurnOnUnprovenPreflight(t *testing.T) {
	base := nativecontrol.InterruptResult{State: nativecontrol.Unknown, Reason: "control_socket_unavailable",
		ThreadID: workerFixtureUUID, TurnID: fixtureInterruptTurn}
	for _, tc := range []struct {
		name string
		edit func(*nativecontrol.InterruptResult) error
	}{
		{"adapter error", func(*nativecontrol.InterruptResult) error { return errors.New("fixture error") }},
		{"attempted", func(r *nativecontrol.InterruptResult) error { r.Attempted = true; return nil }},
		{"different turn", func(r *nativecontrol.InterruptResult) error { r.TurnID = fixtureSecondInterruptTurn; return nil }},
		{"missing session", func(r *nativecontrol.InterruptResult) error { r.ThreadID = ""; return nil }},
		{"unrecognized reason", func(r *nativecontrol.InterruptResult) error { r.Reason = "unclassified"; return nil }},
		{"malformed status", func(r *nativecontrol.InterruptResult) error { r.TurnStatus = "invalid_status"; return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerHoldFixture(t)
			worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
			calls := 0
			interrupt := func(_, _, _ string) (nativecontrol.InterruptResult, error) {
				calls++
				result := base
				err := tc.edit(&result)
				return result, err
			}
			attempt, err := f.db.InterruptNativeTurn(f.grant, "initial", worker.NativeSessionID, fixtureInterruptTurn, interrupt)
			if err != nil || attempt.PreflightDeclined || calls != 1 {
				t.Fatalf("unproven preflight = %+v, %v, calls=%d", attempt, err, calls)
			}
			if _, err := f.db.InterruptNativeTurn(f.grant, "repeat", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 1 {
				t.Fatalf("unproven preflight released the marker: %v, calls=%d", err, calls)
			}
		})
	}
}

func TestNativeInterruptRetainsPendingWhenFinalAuditFails(t *testing.T) {
	f := newWorkerHoldFixture(t)
	grant := f.grant
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	if _, err := f.db.db.Exec(`CREATE TRIGGER fail_interrupt_audit BEFORE INSERT ON events
		WHEN NEW.kind='NATIVE_TURN_INTERRUPT_FINISHED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		return observedInterrupt(thread, turn), nil
	}
	first, err := f.db.InterruptNativeTurn(grant, "interrupt", worker.NativeSessionID, fixtureInterruptTurn, interrupt)
	if err == nil || first.State != NativeWorkerPending || first.Observation != nil || calls != 1 {
		t.Fatalf("failed disposition returned %+v, %v, calls=%d", first, err, calls)
	}
	f.reopen(t)
	if replay, err := f.db.InterruptNativeTurn(grant, "interrupt", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err != nil || !replay.Replayed || replay.State != NativeWorkerPending || calls != 1 {
		t.Fatalf("failed disposition did not preserve pending proof: %+v, %v, calls=%d", replay, err, calls)
	}
	if _, err := f.db.InterruptNativeTurn(grant, "second-request", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 1 {
		t.Fatalf("a pending turn was interrupted again: %v, calls=%d", err, calls)
	}
	if _, err := f.db.db.Exec(`DROP TRIGGER fail_interrupt_audit`); err != nil {
		t.Fatal(err)
	}
	if other, err := f.db.InterruptNativeTurn(grant, "disjoint-turn", worker.NativeSessionID, fixtureSecondInterruptTurn, interrupt); err != nil || other.State != string(nativecontrol.Observed) || calls != 2 {
		t.Fatalf("spent attempt incorrectly blocked another exact turn: %+v, %v, calls=%d", other, err, calls)
	}
}

func TestNativeInterruptPreflightAuditFailureRetainsPairMarker(t *testing.T) {
	f := newWorkerHoldFixture(t)
	worker := f.provision(t, "reviewer", workerFixtureUUID, core.RoleReviewer)
	if _, err := f.db.db.Exec(`CREATE TRIGGER fail_interrupt_audit BEFORE INSERT ON events
		WHEN NEW.kind='NATIVE_TURN_INTERRUPT_FINISHED' BEGIN SELECT RAISE(ABORT,'fixture'); END`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	interrupt := func(_, thread, turn string) (nativecontrol.InterruptResult, error) {
		calls++
		return nativecontrol.InterruptResult{State: nativecontrol.Unknown, Reason: "control_socket_unavailable", ThreadID: thread, TurnID: turn}, nil
	}
	if attempt, err := f.db.InterruptNativeTurn(f.grant, "declined", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || attempt.State != NativeWorkerPending || attempt.PreflightDeclined || calls != 1 {
		t.Fatalf("uncommitted preflight returned %+v, %v, calls=%d", attempt, err, calls)
	}
	if _, err := f.db.InterruptNativeTurn(f.grant, "repeat", worker.NativeSessionID, fixtureInterruptTurn, interrupt); err == nil || calls != 1 {
		t.Fatalf("failed audit released the turn reservation: %v, calls=%d", err, calls)
	}
}

func TestNativeInterruptObservationRequiresMatchingTerminalTurn(t *testing.T) {
	for _, tc := range []struct {
		observation nativecontrol.InterruptResult
		state       nativecontrol.State
	}{
		{nativecontrol.InterruptResult{State: nativecontrol.Observed, Attempted: true, ThreadID: workerFixtureUUID, TurnID: fixtureSecondInterruptTurn, TurnStatus: "interrupted"}, nativecontrol.Mismatch},
		{nativecontrol.InterruptResult{State: nativecontrol.Observed, Attempted: true, ThreadID: workerFixtureUUID, TurnID: fixtureInterruptTurn, TurnStatus: "completed"}, nativecontrol.Unknown},
		{nativecontrol.InterruptResult{State: nativecontrol.Observed, ThreadID: workerFixtureUUID, TurnID: fixtureInterruptTurn, TurnStatus: "interrupted"}, nativecontrol.Unknown},
	} {
		result := checkNativeInterruptObservation(tc.observation, workerFixtureUUID, fixtureInterruptTurn)
		if result.State != tc.state || result.Reason == "" || result.TurnID == fixtureSecondInterruptTurn {
			t.Fatalf("unconfirmed interrupt observation accepted: %+v", result)
		}
	}
}

func observedInterrupt(thread, turn string) nativecontrol.InterruptResult {
	return nativecontrol.InterruptResult{State: nativecontrol.Observed, Attempted: true, ThreadID: thread, TurnID: turn, TurnStatus: "interrupted"}
}
