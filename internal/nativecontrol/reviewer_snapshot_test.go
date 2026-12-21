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

func TestSettledSnapshotArchiveReconcilesExactTurnWithoutResending(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	listed := func(id int) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[{"id":%q,"cwd":%q,"ephemeral":false}],"nextCursor":null}}`, id, testThread, workspace)
	}
	const otherTurn = "11111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		name, status, turn, reason string
		state                      State
	}{
		{"exact archived turn", `"notLoaded"`, testTurn, "", Observed},
		{"different archived turn", `"notLoaded"`, otherTurn, "archived_settled_turn_mismatch", Mismatch},
		{"still loaded", `"idle"`, testTurn, "archive_readback_unconfirmed", Unknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metadata := strings.Replace(threadReply(testThread, workspace, tc.status, "[]"), `"id":2`, `"id":5`, 1)
			replies := append(workspaceProbeReplies(profile, "mxc", "ready"), listed(4), metadata, listed(6),
				fmt.Sprintf(`{"id":7,"result":{"data":[{"id":%q,"status":"completed","items":[]}]}}`, tc.turn))
			var sent bytes.Buffer
			client := newRPCClient(strings.NewReader(strings.Join(replies, "\n")+"\n"), &sent)
			confirmations := 0
			got, err := archiveWorker(client, workspace, profile, testThread, func(archived bool) (bool, error) {
				confirmations++
				if !archived {
					t.Fatal("reconciliation did not read the archived worker")
				}
				return false, nil
			}, true, archiveTurnConstraint{id: testTurn}, &snapshotArchiveGoal{})
			if err != nil || got.State != tc.state || got.Reason != tc.reason || confirmations != 1 {
				t.Fatalf("unexpected archive reconciliation: %+v, confirmations %d, %v", got, confirmations, err)
			}
			if strings.Contains(sent.String(), `"method":"thread/archive"`) {
				t.Fatal("reconciliation resent the archive command")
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
