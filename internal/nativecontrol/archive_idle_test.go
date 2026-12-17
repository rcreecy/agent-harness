package nativecontrol

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestUnusedWritableArchiveDoesNotResendAnUncertainMutation(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	thread := func(id int) string {
		return strings.Replace(threadReply(testThread, workspace, `"idle"`, "[]"), `"id":2`, fmt.Sprintf(`"id":%d`, id), 1)
	}
	for _, tc := range []struct {
		name        string
		fresh       bool
		history     string
		want        string
		reserve     int
		archiveCall bool
	}{
		{"turn history blocks archive", true, fmt.Sprintf(`{"id":7,"result":{"data":[{"id":%q,"status":"completed","items":[]}]}}`, testTurn), "archive_requires_worker_without_turn_history", 0, false},
		{"lost first response", true, `{"id":7,"result":{"data":[]}}`, "archive_write_unconfirmed", 1, true},
		{"archive still unconfirmed after restart", false, `{"id":7,"result":{"data":[]}}`, "prior_archive_attempt_unconfirmed", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := append(workspaceProbeReplies(profile, "mxc", "ready"), `{"id":4,"result":{"data":[],"nextCursor":null}}`,
				thread(5), provisionGoalReply(6), tc.history)
			var sent bytes.Buffer
			calls := 0
			got, err := archiveUnusedWritableWorker(newRPCClient(strings.NewReader(strings.Join(replies, "\n")), &sent), workspace, profile, testThread, func() (bool, error) {
				calls++
				return tc.fresh, nil
			})
			if err != nil || got.Reason != tc.want || calls != tc.reserve || strings.Contains(sent.String(), `"method":"thread/archive"`) != tc.archiveCall {
				t.Fatalf("unexpected archive attempt %+v, %v, reservations=%d; calls: %s", got, err, calls, sent.String())
			}
		})
	}
}

func TestManagedWriterArchiveRejectsReportedOutstandingActivity(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []string
		want    string
	}{
		{"queued work", []string{`{"id":1,"result":{"data":[{}]}}`}, "native_archive_outstanding_activity"},
		{"background terminal", []string{`{"id":1,"result":{"data":[]}}`, `{"id":2,"result":{"data":[{}]}}`}, "native_archive_outstanding_activity"},
		{"incomplete list", []string{`{"id":1,"result":{"data":[],"nextCursor":"later"}}`}, "native_archive_outstanding_activity"},
		{"unsupported queue list", []string{`{"id":1,"error":{"code":-32601,"message":"unavailable"}}`}, "native_archive_queue_unconfirmed"},
		{"missing background terminal list", []string{`{"id":1,"result":{"data":[]}}`, `{"id":2,"result":{}}`}, "native_archive_background_terminals_unconfirmed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(tc.replies, "\n")+"\n"), &sent)
			if reason := outstandingArchiveActivity(client, testThread); reason != tc.want || strings.Contains(sent.String(), `thread/archive`) {
				t.Fatalf("unexpected archive preflight: %s, calls: %s", reason, sent.String())
			}
			client = newRPCClient(strings.NewReader(strings.Join(tc.replies, "\n")+"\n"), &sent)
			if reason := unusedWriterActivity(client, Inspection{Thread: &ThreadState{Status: "idle"}}, nil, testThread); reason != tc.want {
				t.Fatalf("writer recovery did not refuse outstanding or unconfirmed activity: %s", reason)
			}
		})
	}
}

func TestManagedWriterQuiescenceRejectsGoalAddedBetweenReads(t *testing.T) {
	workspace := t.TempDir()
	thread := func(id int) string {
		return strings.Replace(threadReply(testThread, workspace, `"idle"`, "[]"), `"id":2`, fmt.Sprintf(`"id":%d`, id), 1)
	}
	turn := func(id int) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[{"id":%q,"status":"completed","items":[]}]}}`, id, testTurn)
	}
	replies := []string{thread(1), `{"id":2,"result":{"goal":null}}`, turn(3)}
	for id := 4; id <= 7; id++ {
		replies = append(replies, fmt.Sprintf(`{"id":%d,"result":{"data":[]}}`, id))
	}
	replies = append(replies, thread(8), provisionGoalReply(9), turn(10))
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
	if got := inspectQuiescentWorker(client, workspace, testThread); got.State != Unknown || got.Reason != "managed_writer_changed_during_quiescence_readback" {
		t.Fatalf("Goal changed during quiescence readback: %+v, calls: %s", got, &sent)
	}
}

func TestArchiveReloadsOnlyExactColdTerminalWorker(t *testing.T) {
	permitReload := func() error { return nil }
	workspace, profile := t.TempDir(), t.TempDir()
	thread := func(id int, threadID, status string) string {
		return strings.Replace(threadReply(threadID, workspace, fmt.Sprintf("%q", status), "[]"), `"id":2`, fmt.Sprintf(`"id":%d`, id), 1)
	}
	list := func(id int) string { return fmt.Sprintf(`{"id":%d,"result":{"data":[]}}`, id) }
	noGoal := func(id int) string { return fmt.Sprintf(`{"id":%d,"result":{"goal":null}}`, id) }
	latest := func(id int, turnID string) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[{"id":%q,"status":"completed","items":[]}]}}`, id, turnID)
	}
	const otherTurn = "00000000-0000-0000-0000-000000000002"
	const coldTerminals = `{"id":9,"error":{"code":-32600,"message":"thread not found"}}`
	archived := fmt.Sprintf(`{"id":23,"result":{"data":[{"id":%q,"cwd":%q,"ephemeral":false}]}}`, testThread, workspace)
	for _, tc := range []struct {
		name, status, goal, terminals, binding, recoveredTurn string
		expected                                              archiveTurnConstraint
		snapshot, fresh, resume, submit                       bool
		want                                                  string
	}{
		{"settled writer", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, true, true, ""},
		{"completed unhanded writer", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn, completedOnly: true, authorizeReload: permitReload}, false, true, true, true, ""},
		{"reconciled snapshot reviewer", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{authorizeReload: permitReload}, true, true, true, true, ""},
		{"readback authority only", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn}, false, false, false, false, "native_archive_background_terminals_unconfirmed"},
		{"prior archive uncertainty", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, false, true, false, "prior_archive_attempt_unconfirmed"},
		{"different expected turn", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: otherTurn, authorizeReload: permitReload}, false, true, false, false, "native_archive_background_terminals_unconfirmed"},
		{"expected interrupted", "notLoaded", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn, interrupted: true, authorizeReload: permitReload}, false, true, false, false, "native_archive_background_terminals_unconfirmed"},
		{"paused Goal", "notLoaded", provisionGoalReply(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, false, false, "native_archive_background_terminals_unconfirmed"},
		{"already loaded", "idle", noGoal(6), coldTerminals, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, false, false, "native_archive_background_terminals_unconfirmed"},
		{"generic terminal error", "notLoaded", noGoal(6), `{"id":9,"error":{"code":-32603,"message":"unavailable"}}`, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, false, false, "native_archive_background_terminals_unconfirmed"},
		{"native approval request", "notLoaded", noGoal(6), `{"id":9,"method":"item/commandExecution/requestApproval","params":{}}`, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, false, false, "native_archive_background_terminals_unconfirmed"},
		{"outstanding terminal", "notLoaded", noGoal(6), `{"id":9,"result":{"data":[{}]}}`, testThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, false, false, "native_archive_outstanding_activity"},
		{"resumed wrong native thread", "notLoaded", noGoal(6), coldTerminals, anotherThread, testTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, true, false, "archive_thread_reload_binding_mismatch"},
		{"turn changed during reload", "notLoaded", noGoal(6), coldTerminals, testThread, otherTurn, archiveTurnConstraint{id: testTurn, authorizeReload: permitReload}, false, true, true, false, "archive_thread_reload_history_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := append(workspaceProbeReplies(profile, "mxc", "ready"),
				list(4), thread(5, testThread, tc.status), tc.goal, latest(7, testTurn), list(8), tc.terminals,
				thread(10, tc.binding, "idle"),
				thread(11, testThread, "idle"), noGoal(12), latest(13, tc.recoveredTurn),
				list(14), list(15), list(16), list(17),
				thread(18, testThread, "idle"), noGoal(19), latest(20, tc.recoveredTurn),
				`{"id":21,"result":{}}`, thread(22, testThread, "notLoaded"), archived, latest(24, testTurn))
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
			var snapshot *snapshotArchiveGoal
			if tc.snapshot {
				snapshot = &snapshotArchiveGoal{}
			}
			reserved := false
			result, err := archiveWorker(client, workspace, profile, testThread, func(alreadyArchived bool) (bool, error) {
				if alreadyArchived || reserved {
					t.Fatal("unexpected archive reservation")
				}
				reserved = true
				return tc.fresh, nil
			}, !tc.snapshot, tc.expected, snapshot)
			calls := sent.String()
			if err != nil || result.Reason != tc.want || (result.State == Observed) != tc.submit ||
				reserved != (tc.submit || tc.want == "prior_archive_attempt_unconfirmed") ||
				(strings.Count(calls, `"method":"thread/resume"`) == 1) != tc.resume ||
				strings.Contains(calls, `"method":"thread/archive"`) != tc.submit ||
				strings.Contains(calls, `"method":"turn/start"`) {
				t.Fatalf("unexpected reload or archive: %+v, %v, reserved=%t; calls: %s", result, err, reserved, calls)
			}
			if tc.resume && !strings.Contains(calls, fmt.Sprintf(`"params":{"excludeTurns":true,"threadId":%q}`, testThread)) {
				t.Fatalf("resume did not use the exact thread and exclude turns: %s", calls)
			}
		})
	}
}

func TestUnhandedArchiveRequiresCompletedTurn(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	thread := func(id int, status string) string {
		return strings.Replace(threadReply(testThread, workspace, fmt.Sprintf("%q", status), "[]"), `"id":2`, fmt.Sprintf(`"id":%d`, id), 1)
	}
	turn := func(id int, status string) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[{"id":%q,"status":%q,"items":[]}]}}`, id, testTurn, status)
	}
	for _, tc := range []struct {
		before, after, want string
		submitted           bool
	}{
		{"interrupted", "interrupted", "archive_requires_exact_completed_turn", false},
		{"completed", "interrupted", "archived_completed_turn_mismatch", true},
	} {
		t.Run(tc.want, func(t *testing.T) {
			replies := append(workspaceProbeReplies(profile, "mxc", "ready"), `{"id":4,"result":{"data":[]}}`,
				thread(5, "idle"), `{"id":6,"result":{"goal":null}}`, turn(7, tc.before))
			for id := 8; id <= 11; id++ {
				replies = append(replies, fmt.Sprintf(`{"id":%d,"result":{"data":[]}}`, id))
			}
			replies = append(replies, thread(12, "idle"), `{"id":13,"result":{"goal":null}}`, turn(14, tc.before),
				`{"id":15,"result":{}}`, thread(16, "notLoaded"), fmt.Sprintf(`{"id":17,"result":{"data":[{"id":%q,"cwd":%q,"ephemeral":false}]}}`, testThread, workspace), turn(18, tc.after))
			var sent bytes.Buffer
			reserved := false
			result, err := archiveWorker(newRPCClient(strings.NewReader(strings.Join(replies, "\n")), &sent), workspace, profile, testThread,
				func(bool) (bool, error) { reserved = true; return true, nil }, true, archiveTurnConstraint{id: testTurn, completedOnly: true}, nil)
			if err != nil || result.Reason != tc.want || result.State == Observed || reserved != tc.submitted || strings.Contains(sent.String(), `"method":"thread/archive"`) != tc.submitted {
				t.Fatalf("unexpected archive: %+v %v; calls: %s", result, err, &sent)
			}
		})
	}
}

func TestTerminalWorkerReloadsOnlyItsBoundTurn(t *testing.T) {
	workspace := t.TempDir()
	thread := func(id int, status string) string {
		return strings.Replace(threadReply(testThread, workspace, fmt.Sprintf("%q", status), "[]"), `"id":2`, fmt.Sprintf(`"id":%d`, id), 1)
	}
	list := func(id int) string { return fmt.Sprintf(`{"id":%d,"result":{"data":[]}}`, id) }
	noGoal := func(id int) string { return fmt.Sprintf(`{"id":%d,"result":{"goal":null}}`, id) }
	latest := func(id int, status string) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[{"id":%q,"status":%q,"items":[]}]}}`, id, testTurn, status)
	}
	const unknownInventory = "native_archive_background_terminals_unconfirmed"
	const coldInventory = `{"id":5,"error":{"code":-32600,"message":"thread not found"}}`
	denied := errors.New("workspace config did not pass reload validation")
	archived := fmt.Sprintf(`{"id":6,"result":{"data":[{"id":%q,"cwd":%q,"ephemeral":false}]}}`, testThread, workspace)
	for _, tc := range []struct {
		name, expectedTurn, inventory, archiveListing, reason string
		authorize                                             func() error
		wantError                                             error
		reload                                                bool
		turnStatus                                            string
	}{
		{"protected closeout", testTurn, coldInventory, list(6), "", func() error { return nil }, nil, true, "interrupted"},
		{"completed review settlement", testTurn, coldInventory, list(6), "", func() error { return nil }, nil, true, "completed"},
		{"read-only inspection", "", coldInventory, list(6), unknownInventory, nil, nil, false, "completed"},
		{"wrong turn", anotherThread, coldInventory, list(6), unknownInventory, func() error { return nil }, nil, false, "completed"},
		{"matching thread in the error", testTurn, `{"id":5,"error":{"code":-32600,"message":"thread not found: ` + testThread + `"}}`, list(6), "", func() error { return nil }, nil, true, "interrupted"},
		{"different thread in the error", testTurn, `{"id":5,"error":{"code":-32600,"message":"thread not found: ` + anotherThread + `"}}`, list(6), unknownInventory, func() error { return nil }, nil, false, "completed"},
		{"already archived", testTurn, coldInventory, archived, "repair_closeout_requires_reconciling_observed_archive", func() error { return nil }, nil, false, "completed"},
		{"invalid writer configuration", testTurn, coldInventory, list(6), "", func() error { return denied }, denied, false, "completed"},
		{"generic RPC failure", testTurn, `{"id":5,"error":{"code":-32603,"message":"unavailable"}}`, list(6), unknownInventory, func() error { return nil }, nil, false, "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := []string{thread(1, "notLoaded"), noGoal(2), latest(3, tc.turnStatus), list(4), tc.inventory, tc.archiveListing,
				thread(7, "idle"), thread(8, "idle"), noGoal(9), latest(10, tc.turnStatus), list(11), list(12), list(13), list(14),
				thread(15, "idle"), noGoal(16), latest(17, tc.turnStatus)}
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
			result, err := inspectManagedWorkerWithTerminalReload(client, workspace, testThread, tc.expectedTurn, tc.authorize)
			wantCalls := 0
			if tc.reload {
				wantCalls = 1
			}
			calls := sent.String()
			if !errors.Is(err, tc.wantError) || result.Reason != tc.reason || (result.State == Observed) != tc.reload ||
				strings.Count(calls, `"method":"thread/resume"`) != wantCalls ||
				strings.Contains(calls, `"method":"thread/archive"`) || strings.Contains(calls, `"method":"turn/start"`) {
				t.Fatalf("unexpected closeout readback %+v, %v; calls: %s", result, err, calls)
			}
		})
	}
}
