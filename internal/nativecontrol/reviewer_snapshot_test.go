package nativecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestUnmaterializedTurnListRequiresExactErrorAndThread(t *testing.T) {
	const message = "thread " + testThread + " is not materialized yet; thread/turns/list is unavailable before first user message"
	for _, tc := range []struct {
		name, rpcError, extra string
		matched               bool
	}{
		{"exact", fmt.Sprintf(`{"code":-32600,"message":%q}`, message), "", true},
		{"other thread", fmt.Sprintf(`{"code":-32600,"message":%q}`, strings.Replace(message, testThread, "another-thread", 1)), "", false},
		{"method unavailable", `{"code":-32601,"message":"list_turns is not supported yet"}`, "", false},
		{"ambiguous", fmt.Sprintf(`{"code":-32600,"message":%q}`, message), `,"result":{"data":[]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(`{"id":1,"error":`+tc.rpcError+tc.extra+"}\n"), &sent)
			if _, err := readLatestTurn(client, testThread); err == nil || errors.Is(err, errUnmaterializedTurnList) != tc.matched {
				t.Fatalf("unexpected classification: %v", err)
			}
		})
	}
}

func TestSnapshotArchiveGoalLostReplyNeverResends(t *testing.T) {
	workspace := t.TempDir()
	for _, tc := range []struct {
		name, queue, want string
		spent, reserve    bool
		sets              int
	}{
		{"lost reply", `[]`, "snapshot_archive_goal_write_unconfirmed", false, true, 1},
		{"restart and reread null", `[]`, "snapshot_archive_goal_attempt_unconfirmed", true, true, 0},
		{"queued work", `[{}]`, "native_archive_outstanding_activity", false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound := threadReply(testThread, workspace, `"idle"`, "[]")
			replies := []string{
				strings.Replace(bound, `"id":2`, `"id":1`, 1), `{"id":2,"result":{"goal":null}}`,
				`{"id":3,"result":{"data":` + tc.queue + `}}`, `{"id":4,"result":{"data":[]}}`,
				`{"id":5,"result":{"data":[]}}`, `{"id":6,"result":{"data":[]}}`,
				fmt.Sprintf(`{"id":7,"error":{"code":-32600,"message":"thread %s is not materialized yet; thread/turns/list is unavailable before first user message"}}`, testThread),
				strings.Replace(bound, `"id":2`, `"id":8`, 1), `{"id":9,"result":{"goal":null}}`,
			}
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
			reserved := false
			observed, err := materializeSnapshotArchiveGoal(client, workspace, testThread, func() (bool, error) {
				reserved = true
				return !tc.spent, nil
			})
			if err != nil || observed.Reason != tc.want || reserved != tc.reserve {
				t.Fatalf("unexpected recovery result: %+v, reserved %t, %v", observed, reserved, err)
			}
			if strings.Count(sent.String(), `"thread/goal/set"`) != tc.sets || strings.Contains(sent.String(), `"turn/start"`) {
				t.Fatalf("unexpected native mutation: %s", sent.String())
			}
		})
	}
}

func TestSnapshotProvisionStopsBeforeUnreservedGoal(t *testing.T) {
	workspace := t.TempDir()
	var sent bytes.Buffer
	client := newRPCClient(strings.NewReader(strings.Join(provisionReplies(workspace), "\n")+"\n"), &sent)
	result := provisionPausedThreadWithPolicy(context.Background(), client, workspace, "", false, func(string) error { return nil }, func(id string) error {
		if id != testThread {
			t.Fatalf("wrong checkpointed native ID %q", id)
		}
		return errors.New("fixture write already spent")
	})
	var methods []string
	decoder := json.NewDecoder(&sent)
	for decoder.More() {
		var request struct{ Method string }
		if err := decoder.Decode(&request); err != nil {
			t.Fatal(err)
		}
		methods = append(methods, request.Method)
	}
	if result.Reason != "paused_goal_reservation_unconfirmed" || strings.Contains(strings.Join(methods, " "), "thread/goal/set") {
		t.Fatalf("unreserved Goal operation escaped: %+v, %v", result, methods)
	}
}
