package nativecontrol

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestInspectFreshSubmissionRequiresExactOriginalInput(t *testing.T) {
	workspace, profile := t.TempDir(), t.TempDir()
	const text = "bounded original task input"
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(text)))
	item := func(clientID, turnID, input string) string {
		return fmt.Sprintf(`{"id":4,"result":{"data":[{"turnId":%q,"item":{"type":"userMessage","clientId":%q,"content":[{"type":"text","text":%q}]}}],"nextCursor":null}}`,
			turnID, clientID, input)
	}
	soleTurn := fmt.Sprintf(`{"id":3,"result":{"data":[{"id":%q,"status":"inProgress"}],"nextCursor":null}}`, testTurn)
	for _, tc := range []struct {
		name, turns, items string
		ok                 bool
	}{
		{"matching first input", soleTurn, item(anotherThread, testTurn, text), true},
		{"different client input ID", soleTurn, item(testThread, testTurn, text), false},
		{"different input text", soleTurn, item(anotherThread, testTurn, text+" changed"), false},
		{"different containing turn", soleTurn, item(anotherThread, testThread, text), false},
		{"unmaterialized history", `{"id":3,"result":{"data":[],"nextCursor":null}}`, "", false},
		{"unread second page", strings.Replace(soleTurn, `"nextCursor":null`, `"nextCursor":"more"`, 1), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := strings.Join([]string{
				fmt.Sprintf(`{"id":1,"result":{"userAgent":"fixture","codexHome":%q}}`, profile),
				threadReply(testThread, workspace, `"idle"`, "[]"),
				tc.turns, tc.items,
			}, "\n")
			var sent bytes.Buffer
			turn, err := inspectFreshSubmission(newRPCClient(strings.NewReader(reply), &sent),
				workspace, profile, testThread, anotherThread, digest)
			if tc.ok != (err == nil) || (tc.ok && turn.ID != testTurn) {
				t.Fatalf("unexpected first-turn evidence: %+v, %v", turn, err)
			}
			if strings.Contains(sent.String(), "turn/start") || strings.Contains(sent.String(), "thread/resume") {
				t.Fatal("history recovery sent a native execution request")
			}
		})
	}
}
