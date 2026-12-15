package nativecontrol

import (
	"bytes"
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
