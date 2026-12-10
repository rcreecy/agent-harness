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
