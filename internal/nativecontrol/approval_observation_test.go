package nativecontrol

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestApprovalObserverSeparatesTypedRequestsAndClears(t *testing.T) {
	const params = `{"threadId":"thread","turnId":"turn","itemId":"parent","approvalId":"first","startedAtMs":123,"kind":"command","command":"private text","cwd":"C:/fixture"}`
	first := `{"id":7,"method":"item/commandExecution/requestApproval","params":` + params + `}`
	second := `{"id":"7","method":"item/commandExecution/requestApproval","params":` + strings.Replace(params, "first", "second", 1) + `}`
	clear := `{"method":"serverRequest/resolved","params":{"threadId":"thread","requestId":7}}`
	observer := NewApprovalObserver(strings.NewReader(first + "\n" + second + "\n" + clear + "\n"))
	a, err := observer.Next()
	if err != nil || a.Event != "REQUEST_OBSERVED" || a.Category != "COMMAND" || !a.CommandAndCWDPresent || a.RequestID != "7" {
		t.Fatalf("first metadata: %+v %v", a, err)
	}
	b, err := observer.Next()
	if err != nil || b.RequestID == a.RequestID || b.ApprovalID == a.ApprovalID || b.ItemID != a.ItemID || b.PayloadSHA256 == a.PayloadSHA256 {
		t.Fatalf("second metadata: %+v %v", b, err)
	}
	c, err := observer.Next()
	if err != nil || c.Event != "RESOLVED_OBSERVED" || c.RequestID != a.RequestID || c.TurnID != "" {
		t.Fatalf("clear metadata: %+v %v", c, err)
	}
	if _, err := observer.Next(); err != io.EOF {
		t.Fatalf("expected EOF: %v", err)
	}
	encoded, _ := json.Marshal(a)
	if strings.Contains(string(encoded), "private text") || strings.Contains(string(encoded), "C:/fixture") {
		t.Fatal("untrusted native content escaped observation metadata")
	}
}

func TestApprovalObserverRejectsAmbiguousOrOversizedFrames(t *testing.T) {
	for _, raw := range []string{
		`{"id":1,"id":2,"method":"item/commandExecution/requestApproval","params":{}}`,
		`{"id":1,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","threadId":"foreign"}}`,
		`{"id":1.5,"method":"x","params":{"threadId":"t"}}`,
		`{"method":"serverRequest/resolved","params":{"threadId":"t","requestId":7,"turnId":"foreign"}}`,
		`{"id":1,"method":"x","params":{"threadId":"t","turnId":7}}`,
		`{"id":1,"method":"x","params":{"threadId":"t","reason":"\ud800"}}`,
		`{"id":1,"method":"x","result":{},"params":{"threadId":"t"}}`,
		`{"id":1,"method":"x","params":{"threadId":"t\u202e"}}`,
		`{"id":1,"method":"x","params":{"threadId":"t","secret":"` + strings.Repeat("x", maxApprovalFrameBytes) + `"}}`,
	} {
		if _, err := NewApprovalObserver(strings.NewReader(raw)).Next(); err == nil {
			t.Fatal("ambiguous or malformed frame accepted")
		}
	}
}

func TestApprovalObserverKeepsUnqualifiedRequestsReadOnly(t *testing.T) {
	const base = `{"id":1,"method":"item/commandExecution/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":123,"kind":"command","command":"text","cwd":"C:/fixture"}}`
	for _, raw := range []string{
		strings.Replace(base, `"kind":"command"`, `"kind":"writeStdin"`, 1),
		strings.Replace(base, `"kind":"command"`, `"kind":"humanCommand"`, 1),
		strings.Replace(base, `"kind":"command"`, `"kind":"command","networkApprovalContext":{}`, 1),
		strings.Replace(base, `"kind":"command"`, `"kind":"command","additionalPermissions":{}`, 1),
		strings.Replace(base, `"kind":"command"`, `"kind":"command","futureField":true`, 1),
		strings.Replace(base, `"cwd":"C:/fixture"`, `"cwd":null`, 1),
		strings.Replace(base, `item/commandExecution/requestApproval`, `item/permissions/requestApproval`, 1),
	} {
		f, err := NewApprovalObserver(strings.NewReader(raw)).Next()
		if err != nil || f.Category != "UNSUPPORTED" || f.CommandAndCWDPresent {
			t.Fatalf("unsupported request metadata: %+v %v", f, err)
		}
	}
	file := `{"id":2,"method":"item/fileChange/requestApproval","params":{"threadId":"t","turnId":"u","itemId":"i","startedAtMs":123}}`
	f, err := NewApprovalObserver(strings.NewReader(file)).Next()
	if err != nil || f.Category != "FILE_CHANGE" || f.CommandAndCWDPresent {
		t.Fatalf("file request guessed proposal: %+v %v", f, err)
	}
}
