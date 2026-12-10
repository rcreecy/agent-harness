package store

import (
	"errors"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
)

func TestNativeGoalPauseFencesIdentityAndPersistsUncertainAttempts(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	provision, err := s.ReserveNativeWorker(grant, "reviewer-provision", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishNativeWorker(grant, provision.ID, NativeWorkerObserved, workerFixtureUUID); err != nil {
		t.Fatal(err)
	}
	manualReviewer := "12345678-4321-7abc-8abc-123456789abc"
	if err := s.EnrollSessionForProjectRole(manualReviewer, grant.ProjectID, core.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	if err := s.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	edit := func(socket, thread, objective string, budget int64) (nativecontrol.GoalEditResult, error) {
		calls++
		if socket != grant.NativeSocket || thread != workerFixtureUUID || objective != "Sensitive temporary objective" || budget != 100 {
			t.Fatalf("actuator received a different intent or runtime %s %s %d", socket, thread, budget)
		}
		var before string
		if err := s.db.QueryRow(`SELECT response FROM idempotency WHERE scope=? AND request_id=?`,
			"native-goal-pause:"+grant.ProjectID, "pause-attempt").Scan(&before); err != nil || !strings.Contains(before, `"state":"PENDING"`) {
			t.Fatalf("actuator ran before the durable reservation existed: %s, %v", before, err)
		}
		return nativecontrol.GoalEditResult{State: nativecontrol.Unknown, Reason: "goal_write_unconfirmed", Attempted: true,
			ThreadID: thread, Thread: &nativecontrol.ThreadState{Status: "idle"}}, nil
	}
	for _, fenced := range []struct {
		grant   CoordinatorGrant
		session string
	}{
		{planning, workerFixtureUUID},
		{grant, manualReviewer},
		{grant, "fabricated-id"},
	} {
		if _, err := s.PauseNativeGoal(fenced.grant, "pause-attempt", fenced.session, "", 0, edit); err == nil || calls != 0 {
			t.Fatalf("out-of-scope edit reached the actuator: %v, %d calls", err, calls)
		}
	}
	uncertain, err := s.PauseNativeGoal(grant, "pause-attempt", workerFixtureUUID, "Sensitive temporary objective", 100, edit)
	if err != nil || uncertain.State != string(nativecontrol.Unknown) || uncertain.Observation == nil ||
		!uncertain.Observation.Attempted || uncertain.Replayed || uncertain.ProvisionID != provision.ID || calls != 1 {
		t.Fatalf("lost reply disposition = %+v, %v, %d calls", uncertain, err, calls)
	}
	reopened, err := Open(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	replay, err := reopened.PauseNativeGoal(grant, "pause-attempt", workerFixtureUUID, "Sensitive temporary objective", 100, edit)
	if err != nil || !replay.Replayed || replay.State != uncertain.State || replay.Reason != uncertain.Reason || calls != 1 {
		t.Fatalf("durable replay = %+v, %v, %d calls", replay, err, calls)
	}
	if _, err := reopened.PauseNativeGoal(grant, "pause-attempt", workerFixtureUUID, "different objective", 100, edit); err == nil || calls != 1 {
		t.Fatalf("request replay accepted a new payload: %v, %d calls", err, calls)
	}
	if _, err := reopened.PauseNativeGoal(grant, "fresh-attempt", workerFixtureUUID, "", 0, edit); err == nil ||
		!strings.Contains(err.Error(), `"pause-attempt"`) || calls != 1 {
		t.Fatalf("fresh request bypassed uncertain write: %v, %d calls", err, calls)
	}
	if err := reopened.RetireSession(grant.ProjectID, workerFixtureUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.PauseNativeGoal(grant, "new-attempt", workerFixtureUUID, "", 0, edit); err == nil || calls != 1 {
		t.Fatalf("retired reviewer could receive an edit: %v, %d calls", err, calls)
	}
	var stored string
	var records int
	if err := reopened.db.QueryRow(`SELECT response,(SELECT count(*) FROM events WHERE kind LIKE 'NATIVE_GOAL_PAUSE_%')
		FROM idempotency WHERE scope=? AND request_id=?`, "native-goal-pause:"+grant.ProjectID, "pause-attempt").Scan(&stored, &records); err != nil ||
		records != 2 || strings.Contains(stored, "Sensitive temporary objective") || !strings.Contains(stored, `"state":"UNKNOWN"`) {
		t.Fatalf("incorrect durable pause evidence: %s, %d records, %v", stored, records, err)
	}
	if mode, err := reopened.RuntimeDispatchMode(); err != nil || mode != "PAUSED" {
		t.Fatalf("Goal edit changed paused dispatch mode: %s, %v", mode, err)
	}
}

func TestNativeGoalPauseKeepsPendingProofAfterDispositionWriteFailure(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	provision, err := s.ReserveNativeWorker(grant, "reviewer-provision", core.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishNativeWorker(grant, provision.ID, NativeWorkerObserved, workerFixtureUUID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER fail_goal_update BEFORE UPDATE OF response ON idempotency
		BEGIN SELECT RAISE(ABORT, 'fixture disposition write failed'); END`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	edit := func(_, thread, _ string, _ int64) (nativecontrol.GoalEditResult, error) {
		calls++
		return nativecontrol.GoalEditResult{State: nativecontrol.Observed, Attempted: true, ThreadID: thread,
			Thread: &nativecontrol.ThreadState{Status: "active"}, Goal: &nativecontrol.GoalState{Status: "paused"}}, nil
	}
	attempt, err := s.PauseNativeGoal(grant, "pending-attempt", workerFixtureUUID, "", 0, edit)
	if err == nil || attempt.State != NativeWorkerPending || attempt.Reason != "native_goal_disposition_not_committed" || calls != 1 {
		t.Fatalf("failed commit returned %+v, %v, %d calls", attempt, err, calls)
	}
	if _, err := s.db.Exec(`DROP TRIGGER fail_goal_update`); err != nil {
		t.Fatal(err)
	}
	replay, err := s.PauseNativeGoal(grant, "pending-attempt", workerFixtureUUID, "", 0, edit)
	if err != nil || !replay.Replayed || replay.State != NativeWorkerPending || replay.Observation != nil || calls != 1 {
		t.Fatalf("pending replay = %+v, %v, %d calls", replay, err, calls)
	}
	newEdit := func(_, _, _ string, _ int64) (nativecontrol.GoalEditResult, error) {
		return nativecontrol.GoalEditResult{}, errors.New("fixture local preflight declined")
	}
	if _, err := s.PauseNativeGoal(grant, "independent-attempt", workerFixtureUUID, "", 0, newEdit); err == nil {
		t.Fatal("separate request bypassed durable PENDING Goal write")
	}
	if _, err := s.db.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at)
		VALUES(?,'pending-attempt','fixture','{"state":"CLAIMED"}','fixture')`, nativeGoalReconcileScope+grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	if count, _, err := s.unresolvedNativeGoalItems(grant.ProjectID); err != nil || count != 1 {
		t.Fatalf("a foreign idempotency row suppressed the pending Goal: %d, %v", count, err)
	}
	var routable bool
	if err := s.db.QueryRow(`SELECT `+noUnresolvedNativeGoalForRoute+` FROM sessions s WHERE s.id=?`, workerFixtureUUID).Scan(&routable); err != nil || routable {
		t.Fatalf("foreign idempotency row enabled a pending route: %v, %v", routable, err)
	}
	disposition, err := s.ReconcileNativeGoal(grant.ProjectID, grant.MissionID, workerFixtureUUID, "pending-attempt", "isolated runtime readback confirmed the Goal was paused")
	if err != nil || disposition.PriorState != NativeWorkerPending || disposition.State != "RECONCILED_UNKNOWN" {
		t.Fatalf("pending disposition = %+v, %v", disposition, err)
	}
	if count, _, err := s.unresolvedNativeGoalItems(grant.ProjectID); err != nil || count != 0 {
		t.Fatalf("an actual operator disposition did not clear the pending Goal: %d, %v", count, err)
	}
	if err := s.db.QueryRow(`SELECT `+noUnresolvedNativeGoalForRoute+` FROM sessions s WHERE s.id=?`, workerFixtureUUID).Scan(&routable); err != nil || !routable {
		t.Fatalf("operator declaration did not restore Goal routing: %v, %v", routable, err)
	}
	if _, err := s.db.Exec(`UPDATE idempotency SET response=? WHERE scope=? AND request_id='pending-attempt'`,
		Marshal(disposition), nativeGoalReconcileScope+grant.ProjectID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE events SET payload=json_remove(payload,'$.result.disposition') WHERE kind='NATIVE_GOAL_PAUSE_RECONCILED'`); err != nil {
		t.Fatal(err)
	}
	if legacy, err := s.ReconcileNativeGoal(grant.ProjectID, grant.MissionID, workerFixtureUUID, "pending-attempt", disposition.Reason); err != nil || legacy != disposition {
		t.Fatalf("legacy disposition with matching operator audit did not replay: %+v, %v", legacy, err)
	}
	replay, err = s.PauseNativeGoal(grant, "pending-attempt", workerFixtureUUID, "", 0, edit)
	if err != nil || !replay.Replayed || replay.State != NativeWorkerPending || calls != 1 {
		t.Fatalf("disposition changed original replay = %+v, %v, %d calls", replay, err, calls)
	}
	failed, err := s.PauseNativeGoal(grant, "independent-attempt", workerFixtureUUID, "", 0, newEdit)
	if err != nil || failed.State != NativeWorkerFailedDefinite || failed.Observation != nil {
		t.Fatalf("local preflight failure = %+v, %v", failed, err)
	}
}

func TestNativeGoalReconciliationScopesPossibleWritesAcrossGrantRotation(t *testing.T) {
	s, planning, _ := sessionAuthorityFixture(t)
	grant := issueNativeWorkerFixture(t, s, planning)
	peerID := "12345678-4321-7abc-8abc-123456789abc"
	for request, thread := range map[string]string{"reviewer-one": workerFixtureUUID, "reviewer-two": peerID} {
		provision, err := s.ReserveNativeWorker(grant, request, core.RoleReviewer)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishNativeWorker(grant, provision.ID, NativeWorkerObserved, thread); err != nil {
			t.Fatal(err)
		}
	}
	possible := func(_, thread, _ string, _ int64) (nativecontrol.GoalEditResult, error) {
		return nativecontrol.GoalEditResult{State: nativecontrol.Mismatch, Attempted: true, ThreadID: thread,
			Reason: "paused_goal_readback_mismatch"}, nil
	}
	if _, err := s.PauseNativeGoal(grant, "possible-write", workerFixtureUUID, "", 0, possible); err != nil {
		t.Fatal(err)
	}
	readUnavailable := func(_, _, _ string, _ int64) (nativecontrol.GoalEditResult, error) {
		return nativecontrol.GoalEditResult{State: nativecontrol.Unknown, Reason: "thread_read_unavailable"}, nil
	}
	for _, request := range []string{"read-timeout", "unrelated-session"} {
		readFailure, err := s.PauseNativeGoal(grant, request, peerID, "", 0, readUnavailable)
		if err != nil || readFailure.State != string(nativecontrol.Unknown) || readFailure.Observation == nil || readFailure.Observation.Attempted {
			t.Fatalf("unrelated reviewer or read-only failure blocked: %+v, %v", readFailure, err)
		}
	}
	if _, err := s.RevokeCoordinatorGrant(grant.ProjectID, grant.Version); err != nil {
		t.Fatal(err)
	}
	checkFence := func(project, mission, session string, want bool) {
		t.Helper()
		tx, err := s.db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		unresolved, err := unresolvedNativeGoalEffect(tx, project, mission, session)
		if err != nil || unresolved != want {
			t.Fatalf("unresolved effect for %q %q %q = %t, %v, want %t", project, mission, session, unresolved, err, want)
		}
	}
	checkFence(grant.ProjectID, "", "", true)
	checkFence(grant.ProjectID, grant.MissionID, "", true)
	checkFence(grant.ProjectID, grant.MissionID, workerFixtureUUID, true)
	checkFence(grant.ProjectID, grant.MissionID, peerID, false)
	checkFence(grant.ProjectID, "different-mission", workerFixtureUUID, false)
	checkFence("different-project", grant.MissionID, workerFixtureUUID, false)
	for _, mismatch := range []struct{ project, mission, session, request string }{
		{"different-project", grant.MissionID, workerFixtureUUID, "possible-write"},
		{grant.ProjectID, "different-mission", workerFixtureUUID, "possible-write"},
		{grant.ProjectID, grant.MissionID, peerID, "possible-write"},
		{grant.ProjectID, grant.MissionID, workerFixtureUUID, "different-request"},
		{grant.ProjectID, grant.MissionID, peerID, "read-timeout"},
	} {
		if _, err := s.ReconcileNativeGoal(mismatch.project, mismatch.mission, mismatch.session, mismatch.request, "checked isolated runtime status"); err == nil {
			t.Fatalf("out-of-scope disposition accepted: %+v", mismatch)
		}
	}
	disposition, err := s.ReconcileNativeGoal(grant.ProjectID, grant.MissionID, workerFixtureUUID, "possible-write", "checked isolated runtime status")
	if err != nil || disposition.PriorState != string(nativecontrol.Mismatch) || disposition.GrantVersion != grant.Version {
		t.Fatalf("historical reconciliation after revocation = %+v, %v", disposition, err)
	}
	replay, err := s.ReconcileNativeGoal(grant.ProjectID, grant.MissionID, workerFixtureUUID, "possible-write", "checked isolated runtime status")
	if err != nil || replay != disposition {
		t.Fatalf("disposition replay = %+v, %v", replay, err)
	}
	if _, err := s.ReconcileNativeGoal(grant.ProjectID, grant.MissionID, workerFixtureUUID, "possible-write", "changed reason"); err == nil {
		t.Fatal("historical disposition was overwritten")
	}
	checkFence(grant.ProjectID, "", "", false)
	var events int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE kind='NATIVE_GOAL_PAUSE_RECONCILED'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("expected one audit event, got %d, %v", events, err)
	}
}
