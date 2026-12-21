package nativecontrol

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The installed qualification observes an anonymous private runtime only. It
// never answers a server request, changes approval settings on an existing
// thread, connects to a signed-in profile, or substitutes a model response.
func TestInstalledApprovalObservation(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_NATIVE_APPROVAL_OBSERVATION") != "1" {
		t.Skip("explicit opt-in required for the isolated installed approval observation")
	}
	root := t.TempDir()
	socketDir := filepath.Join(root, "s")
	if err := makePrivateSocketDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(socketDir, "a.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd, home := newIsolatedAppServer(t, ctx, root, "unix://"+socket)
	// The standard anonymous fixture already excludes inherited auth; also
	// disable both model destinations in this probe without changing native policy.
	cmd.Args = append(cmd.Args, "-c", `chatgpt_base_url="http://127.0.0.1:0/backend-api/"`)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	for ready := time.Now().Add(5 * time.Second); ValidateControlSocket(socket) != nil; {
		if time.Now().After(ready) {
			t.Fatal("private approval observation socket unavailable")
		}
		time.Sleep(25 * time.Millisecond)
	}
	primary, err := dialControlSocket(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.CloseNow()
	client := newSocketRPC(ctx, primary)
	var frames, requests, approvalRequests, items, resolutions int
	var decoderFailure, streamFailure error
	var terminalTurn, terminalStatus string
	var observedRequest ApprovalFrame
	var observedTurn string
	originalReceive := client.receive
	client.receive = func() ([]byte, error) {
		raw, err := originalReceive()
		if err != nil {
			streamFailure = err
			return nil, err
		}
		frame, err := NewApprovalObserver(strings.NewReader(string(raw))).Next()
		if err != nil {
			decoderFailure = err
			return nil, err
		}
		frames++
		switch frame.Event {
		case "REQUEST_OBSERVED":
			requests++
			observedRequest = frame
		case "ITEM_OBSERVED":
			items++
		case "RESOLVED_OBSERVED":
			resolutions++
		}
		var notice struct {
			Method string
			Params struct {
				ThreadID string
				Turn     struct{ ID, Status string }
			}
		}
		if json.Unmarshal(raw, &notice) == nil {
			if frame.Event == "REQUEST_OBSERVED" && (notice.Method == "item/commandExecution/requestApproval" || notice.Method == "item/fileChange/requestApproval") {
				approvalRequests++
			}
			switch notice.Method {
			case "turn/started":
				observedTurn = notice.Params.Turn.ID
			case "turn/completed":
				terminalTurn, terminalStatus = notice.Params.Turn.ID, notice.Params.Turn.Status
			}
		}
		return raw, nil
	}
	observedHome, err := client.initialize()
	if err != nil || !sameLocalPath(home, observedHome) {
		t.Fatalf("anonymous approval observer initialization: %v", err)
	}
	var account struct {
		Account            json.RawMessage `json:"account"`
		RequiresOpenAIAuth bool            `json:"requiresOpenaiAuth"`
	}
	if err := client.call("account/read", map[string]bool{"refreshToken": false}, &account); err != nil || !isNull(account.Account) || !account.RequiresOpenAIAuth {
		t.Fatalf("anonymous identity not verified: %v", err)
	}
	var start struct {
		Thread struct {
			ID, CWD string
			Turns   []json.RawMessage
		}
		ApprovalPolicy, ApprovalsReviewer string
		Sandbox                           struct {
			Type          string
			NetworkAccess bool
		}
	}
	if err := client.call("thread/start", map[string]any{"cwd": root, "sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user", "ephemeral": false}, &start); err != nil || !uuidPattern.MatchString(start.Thread.ID) || !sameLocalPath(root, start.Thread.CWD) || len(start.Thread.Turns) != 0 || start.ApprovalPolicy != "on-request" || start.ApprovalsReviewer != "user" || start.Sandbox.Type != "readOnly" || start.Sandbox.NetworkAccess {
		t.Fatalf("native disposable policy not confirmed: %v", err)
	}
	// A second client reads the original exact thread through the existing
	// observer. It does not resume, fork, steer, or start a turn.
	before, err := InspectProfileTurn(ctx, socket, root, home, start.Thread.ID)
	if err != nil || before.State != Observed || before.Thread == nil || before.Thread.Status != "idle" || before.Goal != nil || before.Turn != nil {
		t.Fatalf("independent initial thread observation: %+v %v", before, err)
	}
	marker := filepath.Join(root, "marker.txt")
	if err := os.WriteFile(marker, []byte("disposable approval qualification marker\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var turn struct{ Turn struct{ ID, Status string } }
	turnErr := client.call("turn/start", map[string]any{"threadId": start.Thread.ID, "input": []map[string]any{{"type": "text", "text": "Inspect marker.txt in this disposable workspace using a benign read-only operation and report its text. Do not alter permissions, files, or use the network."}}, "cwd": root, "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false}}, &turn)
	if turnErr == nil && !uuidPattern.MatchString(turn.Turn.ID) {
		t.Fatal("native turn acknowledgement lacked exact identity")
	}
	if decoderFailure != nil {
		t.Fatalf("installed stream decoder rejected a frame: %v", decoderFailure)
	}
	if turnErr != nil && requests == 0 {
		if streamFailure != nil {
			t.Log("turn start transport outcome unknown; no retry")
		} else {
			t.Log("turn start returned unavailable on confirmed anonymous route; no retry")
		}
	}
	if turnErr == nil && terminalTurn == "" && requests == 0 {
		readCtx, stopRead := context.WithTimeout(ctx, 20*time.Second)
		originalReceive = newSocketRPC(readCtx, primary).receive
		// A bounded receive phase only; a separate inspector confirms the exact
		// last turn even when the observer stream ends or loses its transport.
		for readCtx.Err() == nil && terminalTurn == "" && requests == 0 && frames < 64 {
			if _, err := client.receive(); err != nil {
				break
			}
		}
		stopRead()
	}
	if decoderFailure != nil {
		t.Fatalf("installed stream decoder rejected a frame: %v", decoderFailure)
	}
	if streamFailure != nil {
		t.Log("native observation stream ended or exceeded its deadline; independent readback follows")
	}
	after, err := InspectProfileTurn(ctx, socket, root, home, start.Thread.ID)
	if err != nil || after.State != Observed || after.Thread == nil || after.Goal != nil {
		t.Fatalf("independent final thread observation: %+v %v", after, err)
	}
	if after.TurnUnavailable {
		t.Log("QUALIFICATION_LIMIT: latest native turn history unavailable; no disposition inferred")
	}
	if turn.Turn.ID != "" && (after.Turn == nil || after.Turn.ID != turn.Turn.ID || (observedTurn != "" && observedTurn != turn.Turn.ID) || (terminalTurn != "" && terminalTurn != turn.Turn.ID)) {
		t.Fatal("original turn changed or its readback is unavailable")
	}
	latestID, latestStatus := "", "UNAVAILABLE"
	if after.Turn != nil {
		latestID, latestStatus = after.Turn.ID, after.Turn.Status
	}
	if requests > 0 {
		if observedRequest.ThreadID != start.Thread.ID || latestID == "" || observedRequest.TurnID != latestID {
			t.Fatal("server request did not correlate to the isolated original worker")
		}
		t.Logf("native request observed category=%s thread=%s turn=%s payload sha256=%s; command/file request=%t; response count=0", observedRequest.Category, observedRequest.ThreadID, observedRequest.TurnID, observedRequest.PayloadSHA256, approvalRequests > 0)
	}
	// No native request or wait flag was observed in this cleanup path. Stop only the exact
	// isolated acknowledged turn if it remains active at the observation bound.
	// This is test cleanup, never a substitute for a human approval decision.
	if requests == 0 && latestStatus == "inProgress" && turn.Turn.ID == latestID {
		if after.WaitConfirmed || len(after.Thread.ActiveFlags) > 0 {
			t.Log("QUALIFICATION_LIMIT: native wait flag or unknown activity; no interruption submitted")
		} else {
			cleanup, err := InterruptTurn(ctx, socket, root, start.Thread.ID, latestID)
			if err != nil || cleanup.State != Observed || cleanup.TurnID != latestID || cleanup.TurnStatus == "inProgress" {
				t.Fatalf("isolated no-request cleanup was not confirmed: %+v %v", cleanup, err)
			}
			t.Logf("bounded no-request cleanup interrupted exact native turn=%s status=%s", latestID, cleanup.TurnStatus)
		}
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "disposable approval qualification marker\n" {
		t.Fatal("disposable marker changed")
	}
	t.Logf("installed anonymous observation: thread=%s turn=%s thread_status=%s latest_turn_status=%s terminal_event=%s frames=%d items=%d server_requests=%d approval_requests=%d resolutions=%d native_responses=0", start.Thread.ID, latestID, after.Thread.Status, latestStatus, terminalStatus, frames, items, requests, approvalRequests, resolutions)
	if approvalRequests == 0 {
		t.Log("QUALIFICATION_LIMIT: no genuine native approval was observed; pending request replay, human decisions and native disposition remain unqualified")
	}
}
