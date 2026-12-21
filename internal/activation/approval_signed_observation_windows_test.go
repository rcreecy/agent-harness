//go:build windows

package activation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
	"github.com/coder/websocket"
)

// TestSignedInApprovalObservation is an attended, separate disposable native
// protocol probe. It never sends JSON-RPC server responses. Only the official
// native terminal may present a human decision, and no Harness task is accepted.
func TestSignedInApprovalObservation(t *testing.T) {
	if os.Getenv("AGENT_HARNESS_SIGNED_IN_APPROVAL_OBSERVATION") != "1" {
		t.Skip("explicit signed-in qualification opt-in required")
	}
	profile := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE")
	codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	userHome, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(userHome, ".codex")
	if requireDirectCoordinatorPath(profile) != nil || containsPath(ordinary, profile) || containsPath(profile, ordinary) || nativecontrol.ValidateExecutable(codex) != nil {
		t.Fatal("requires an explicit separate direct signed-in profile and approved Codex executable")
	}
	lab, err := os.MkdirTemp("", "aha-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if samePath(filepath.Dir(lab), os.TempDir()) && strings.HasPrefix(filepath.Base(lab), "aha-") {
			if err := os.RemoveAll(lab); err != nil {
				t.Errorf("disposable approval lab cleanup: %v", err)
			}
		}
	})
	workspace, appData, socketDir := filepath.Join(lab, "repo"), filepath.Join(lab, "appdata"), filepath.Join(lab, "s")
	for _, dir := range []string{workspace, appData, socketDir} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := productiveTaskPrivateDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"go.mod": "module example.invalid/approvalfixture\n\ngo 1.23\n", "calc.go": "package calculator\n\nfunc Add(a, b int) int { return a + b }\n", "calc_test.go": "package calculator\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) { if Add(13, -6) != 7 { t.Fatal(\"incorrect sum\") } }\n"}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(workspace, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	socket := filepath.Join(socketDir, "a.sock")
	args := []string{"app-server", "--listen", "unix://" + socket, "--disable", "apps", "--disable", "plugins", "--disable", "hooks", "-c", `cli_auth_credentials_store="file"`, "-c", `forced_login_method="chatgpt"`, "-c", `model_provider="openai"`, "-c", `model_reasoning_effort="low"`, "-c", `web_search="disabled"`, "-c", `project_doc_max_bytes=0`, "-c", fmt.Sprintf(`projects={%q={trust_level="trusted"}}`, workspace)}
	server := exec.CommandContext(ctx, codex, args...)
	server.Dir = workspace
	server.Env = productiveReviewerEnvironment(profile, appData, lab)
	server.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	var startup productiveTaskStartupLog
	server.Stderr = &startup
	if err := server.Start(); err != nil {
		t.Fatal("disposable approval runtime failed to start")
	}
	exited := make(chan error, 1)
	go func() { exited <- server.Wait() }()
	defer func() { _ = server.Process.Kill(); <-exited }()
	for deadline := time.Now().Add(5 * time.Second); nativecontrol.ValidateControlSocket(socket) != nil; {
		if time.Now().After(deadline) {
			t.Fatalf("disposable approval runtime unavailable (%s)", startup.classification())
		}
		time.Sleep(25 * time.Millisecond)
	}
	primary, err := connectProductiveTaskObserver(ctx, socket, profile, false)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.conn.CloseNow()
	var started struct {
		Thread                            productiveTaskThread
		ApprovalPolicy, ApprovalsReviewer string
		Sandbox                           struct {
			Type          string
			NetworkAccess bool
		}
	}
	if err := primary.call(ctx, "thread/start", map[string]any{"cwd": workspace, "sandbox": "read-only", "approvalPolicy": "on-request", "approvalsReviewer": "user", "ephemeral": false}, &started); err != nil || !nativequeue.ValidThreadID(started.Thread.ID) || !samePath(started.Thread.CWD, workspace) || len(started.Thread.Turns) != 0 || started.Thread.Ephemeral == nil || *started.Thread.Ephemeral || started.Thread.Status.Type != "idle" || started.ApprovalPolicy != "on-request" || started.ApprovalsReviewer != "user" || started.Sandbox.Type != "readOnly" || started.Sandbox.NetworkAccess {
		t.Fatalf("disposable reviewer policy not observed: %v", err)
	}
	thread := started.Thread.ID
	// One native start, no retries. The fixture review may legitimately need
	// native approval when the compiler or test cache cannot be accessed.
	primary.request++
	startRequest := primary.request
	input := []map[string]any{{"type": "text", "text": "Independently review the disposable Go calculator and its test. Try `go test ./...` from this workspace using normal native permissions; if the command cannot run, report the exact limitation. Do not change files, policy, environment, or use network access. Use only a one-time native approval if genuinely required by Codex; do not request persistent permission. Report the observed result."}}
	data, err := json.Marshal(map[string]any{"id": startRequest, "method": "turn/start", "params": map[string]any{"threadId": thread, "input": input, "cwd": workspace, "approvalPolicy": "on-request", "approvalsReviewer": "user", "sandboxPolicy": map[string]any{"type": "readOnly", "networkAccess": false}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := primary.conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatal("one signed-in turn submission unconfirmed; no retry")
	}
	var turn, terminalStatus string
	var first nativecontrol.ApprovalFrame
	var genuine bool
	observeCtx, stopObserve := context.WithTimeout(ctx, 90*time.Second)
	for count := 0; count < 256 && first.RequestID == "" && terminalStatus == ""; count++ {
		frame, meta, err := readSignedApprovalFrame(observeCtx, primary)
		if err != nil {
			stopObserve()
			t.Fatalf("initial signed-in observation unavailable: %v", err)
		}
		if frame.Method == "" && string(frame.ID) == strconv.Itoa(startRequest) {
			var response struct{ Turn productiveTaskTurn }
			if frame.Error != nil || json.Unmarshal(frame.Result, &response) != nil || !nativequeue.ValidThreadID(response.Turn.ID) {
				stopObserve()
				t.Fatal("native turn acknowledgement unconfirmed")
			}
			if turn != "" && turn != response.Turn.ID {
				stopObserve()
				t.Fatal("turn acknowledgement differed from observed turn")
			}
			turn = response.Turn.ID
		}
		if frame.Method == "turn/started" || frame.Method == "turn/completed" {
			id, status, err := signedApprovalTurn(frame, thread)
			if err != nil {
				stopObserve()
				t.Fatal(err)
			}
			if turn != "" && turn != id {
				stopObserve()
				t.Fatal("foreign native turn observed")
			}
			turn = id
			if frame.Method == "turn/completed" {
				terminalStatus = status
				fmt.Printf("HARNESS_SIGNED_APPROVAL_TURN_EVENT thread=%s turn=%s status=%s\n", thread, turn, terminalStatus)
			}
		}
		if meta.Event == "REQUEST_OBSERVED" {
			first = meta
			genuine = frame.Method == "item/commandExecution/requestApproval" || frame.Method == "item/fileChange/requestApproval"
		}
	}
	stopObserve()
	seen, err := nativecontrol.InspectProfileTurn(ctx, socket, workspace, profile, thread)
	if err != nil || seen.State != nativecontrol.Observed || seen.Turn == nil || seen.Turn.ID != turn || seen.Goal != nil {
		t.Fatalf("independent signed-in turn readback unconfirmed: %+v %v", seen, err)
	}
	if first.RequestID == "" {
		if terminalStatus != "" && seen.Turn.Status != terminalStatus {
			t.Fatal("native terminal notification disagrees with independent turn status")
		}
		if seen.Turn.Status == "inProgress" {
			t.Fatal("no genuine request observed before bound; exact turn remains active in disposable runtime")
		}
		t.Logf("QUALIFICATION_LIMIT: signed-in turn %s naturally reached %s without observed native request", turn, seen.Turn.Status)
	} else {
		if first.ThreadID != thread || first.TurnID != turn || !seen.WaitConfirmed || seen.Thread == nil || !slices.Contains(seen.Thread.ActiveFlags, "waitingOnApproval") {
			t.Fatal("request does not match the independently observed original native approval wait")
		}
		fmt.Printf("HARNESS_SIGNED_APPROVAL_OBSERVED thread=%s turn=%s category=%s genuine_command_file=%t request_id=%q item_id=%q approval_id=%q payload_sha256=%s native_responses=0\n", thread, turn, first.Category, genuine, first.RequestID, first.ItemID, first.ApprovalID, first.PayloadSHA256)
		// Separate read-only native observation client. No permission override,
		// turn start, fork, or response is sent while the approval is pending.
		replayed, replaySafe := observeSignedApprovalReplay(ctx, t, socket, profile, workspace, thread, turn, first)
		if !replaySafe {
			t.Fatal("separate resume was not confirmed; no native prompt opened or response sent")
		}
		fmt.Printf("HARNESS_SIGNED_APPROVAL_REPLAY observed=%t\n", replayed)
		still, err := nativecontrol.InspectProfileTurn(ctx, socket, workspace, profile, thread)
		if err != nil || still.State != nativecontrol.Observed || still.Turn == nil || still.Turn.ID != turn || !still.WaitConfirmed || still.Thread == nil || !slices.Contains(still.Thread.ActiveFlags, "waitingOnApproval") {
			t.Fatal("native wait no longer confirmed after separate replay observation; no prompt relaunch or response")
		}
		remaining := time.Until(time.Now().Add(2 * time.Minute))
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < remaining {
			remaining = time.Until(deadline)
		}
		if remaining <= 0 {
			t.Fatal("native decision observation deadline expired")
		}
		title := "Agent Harness approval observation " + turn[len(turn)-8:]
		decisionDeadline := time.Now().Add(remaining)
		decisionCtx, stopDecision := context.WithDeadline(ctx, decisionDeadline)
		defer stopDecision()
		_, closeTerminal := openDirectWorkerTerminal(t, decisionCtx, codex, socket, workspace, profile, appData, t.TempDir(), thread, strconv.FormatInt(remaining.Milliseconds(), 10), title, "Review the exact native approval request. Use its native controls only. Leave chat input empty.", filepath.Dir(lab))
		defer closeTerminal()
		fmt.Printf("HARNESS_SIGNED_APPROVAL_NATIVE_PROMPT title=%q thread=%s turn=%s deadline_ms=%d\n", title, thread, turn, decisionDeadline.UnixMilli())
		clearedRequests := map[string]bool{}
		observedRequests := map[string]nativecontrol.ApprovalFrame{first.RequestID: first}
		for count := 0; count < 256 && terminalStatus == ""; count++ {
			frame, meta, err := readSignedApprovalFrame(decisionCtx, primary)
			if err != nil {
				stopDecision()
				last, readErr := nativecontrol.InspectProfileTurn(ctx, socket, workspace, profile, thread)
				if readErr == nil && last.State == nativecontrol.Observed && last.Turn != nil && last.Turn.ID == turn && last.Thread != nil {
					t.Fatalf("native decision observation ended: same original turn %s, status=%s wait_confirmed=%t; no decision inferred", turn, last.Turn.Status, last.WaitConfirmed)
				}
				t.Fatalf("native decision observation unavailable: %v; exact terminal disposition unconfirmed", err)
			}
			if meta.Event == "RESOLVED_OBSERVED" && meta.ThreadID == thread {
				if _, ok := observedRequests[meta.RequestID]; ok && !clearedRequests[meta.RequestID] {
					clearedRequests[meta.RequestID] = true
					fmt.Printf("HARNESS_SIGNED_APPROVAL_CLEARED thread=%s turn=%s request_id=%q native_responses=0\n", thread, turn, meta.RequestID)
				}
			}
			if meta.Event == "REQUEST_OBSERVED" {
				if meta.ThreadID != thread || meta.TurnID != turn {
					t.Fatal("additional request belongs to a foreign native turn")
				}
				if prior, ok := observedRequests[meta.RequestID]; ok {
					if prior.PayloadSHA256 != meta.PayloadSHA256 || prior.ItemID != meta.ItemID || prior.ApprovalID != meta.ApprovalID {
						t.Fatal("request identity changed while pending")
					}
				} else {
					if len(observedRequests) >= 6 {
						t.Fatal("bounded native request budget exhausted")
					}
					observedRequests[meta.RequestID] = meta
					fmt.Printf("HARNESS_SIGNED_APPROVAL_ADDITIONAL_WAIT category=%s thread=%s turn=%s request_id=%q item_id=%q approval_id=%q payload_sha256=%s\n", meta.Category, meta.ThreadID, meta.TurnID, meta.RequestID, meta.ItemID, meta.ApprovalID, meta.PayloadSHA256)
				}
			}
			if frame.Method == "item/completed" && meta.ThreadID == thread && meta.TurnID == turn && observedApprovalItem(observedRequests, meta.ItemID) {
				var outcome struct{ Item struct{ Status string } }
				if json.Unmarshal(frame.Params, &outcome) == nil {
					switch outcome.Item.Status {
					case "completed", "failed", "declined":
						fmt.Printf("HARNESS_SIGNED_APPROVAL_ITEM_OUTCOME status=%s thread=%s turn=%s item_id=%q\n", outcome.Item.Status, thread, turn, meta.ItemID)
					}
				}
			}
			if frame.Method == "turn/completed" {
				id, status, err := signedApprovalTurn(frame, thread)
				if err != nil || id != turn {
					t.Fatal("terminal notification did not match original turn")
				}
				terminalStatus = status
				fmt.Printf("HARNESS_SIGNED_APPROVAL_TURN_EVENT thread=%s turn=%s status=%s\n", thread, turn, terminalStatus)
			}
		}
		if terminalStatus == "" {
			t.Fatal("native observation frame bound ended without a terminal event; no terminal result inferred")
		}
		after, err := confirmSignedApprovalTerminal(ctx, turn, terminalStatus, func(readCtx context.Context) (nativecontrol.Inspection, error) {
			return nativecontrol.InspectProfileTurn(readCtx, socket, workspace, profile, thread)
		})
		if err != nil {
			t.Fatalf("original terminal turn not independently confirmed: %v", err)
		}
		t.Logf("signed-in exact original native turn=%s terminal=%s thread_status=%s requests=%d cleared=%d replay=%t; no Harness approval response or human decision inferred from clearance", turn, after.Turn.Status, after.Thread.Status, len(observedRequests), len(clearedRequests), replayed)
	}
	for name, body := range files {
		data, err := os.ReadFile(filepath.Join(workspace, name))
		if err != nil || string(data) != body {
			t.Fatal("read-only review modified a disposable source file")
		}
	}
}

func readSignedApprovalFrame(ctx context.Context, observer *productiveTaskObserver) (productiveTaskRPCFrame, nativecontrol.ApprovalFrame, error) {
	kind, raw, err := observer.conn.Read(ctx)
	if err != nil || kind != websocket.MessageText {
		return productiveTaskRPCFrame{}, nativecontrol.ApprovalFrame{}, errors.New("native event stream unavailable")
	}
	meta, err := nativecontrol.NewApprovalObserver(strings.NewReader(string(raw))).Next()
	if err != nil {
		return productiveTaskRPCFrame{}, meta, err
	}
	var frame productiveTaskRPCFrame
	if json.Unmarshal(raw, &frame) != nil {
		return frame, meta, errors.New("native frame metadata invalid")
	}
	return frame, meta, nil
}

// The recovered-turn probe only records native metadata. In particular, an
// unrelated item notification cannot make it answer or relaunch the worker.
func observeRecoveredSignedInApproval(t *testing.T, ctx context.Context, grant store.CoordinatorGrant, workspace store.Workspace, thread, turn string) (string, nativecontrol.ApprovalFrame) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	peer, err := connectProductiveTaskObserver(ctx, grant.NativeSocket, grant.SnapshotReviewerProfile, false)
	if err != nil {
		t.Fatal("confirmed native wait; diagnostic observer unavailable")
	}
	defer peer.conn.CloseNow()
	peer.threadID, peer.turnID = thread, turn
	peer.request++
	data, _ := json.Marshal(map[string]any{"id": peer.request, "method": "thread/resume", "params": map[string]any{"threadId": thread, "excludeTurns": true}})
	if err := peer.conn.Write(ctx, websocket.MessageText, data); err != nil {
		t.Fatal("confirmed native wait; resume observation unavailable")
	}
	var confirmed bool
	var request nativecontrol.ApprovalFrame
	var kind string
	for count := 0; count < 64; count++ {
		frame, meta, err := readSignedApprovalFrame(ctx, peer)
		if err != nil {
			break
		}
		if frame.Method == "" && string(frame.ID) == strconv.Itoa(peer.request) {
			var response struct {
				Thread                            productiveTaskThread
				ApprovalPolicy, ApprovalsReviewer string
				Sandbox                           struct {
					Type          string
					NetworkAccess bool
					WritableRoots []string
				}
			}
			if confirmed || frame.Error != nil || json.Unmarshal(frame.Result, &response) != nil ||
				response.Thread.ID != thread || !samePath(response.Thread.CWD, workspace.Directory) ||
				response.Thread.Status.Type != "active" || response.Thread.Ephemeral == nil || *response.Thread.Ephemeral ||
				response.ApprovalPolicy != "on-request" || response.ApprovalsReviewer != "user" ||
				response.Sandbox.Type != "readOnly" || response.Sandbox.NetworkAccess || len(response.Sandbox.WritableRoots) != 0 {
				t.Fatal("confirmed native wait; exact unchanged reviewer route not established")
			}
			confirmed = true
		}
		if meta.Event == "REQUEST_OBSERVED" && meta.ThreadID == thread && meta.TurnID == turn {
			request = meta
			kind, _ = classifyFreshApproval(peer, frame)
		}
		if meta.Event == "RESOLVED_OBSERVED" && meta.ThreadID == thread && request.Event != "" && meta.RequestID == request.RequestID {
			t.Fatal("native request cleared during replay observation; no human decision inferred")
		}
		if confirmed && request.Event != "" {
			t.Logf("previously confirmed native wait on original turn %s; replay observed category=%s kind=%q request=%s item=%s approval=%s payload_sha256=%s; continued pending status unconfirmed; no native response sent", turn, request.Category, kind, request.RequestID, request.ItemID, request.ApprovalID, request.PayloadSHA256)
			return kind, request
		}
	}
	t.Fatalf("confirmed native wait on original turn %s; exact request replay unconfirmed; no native response sent", turn)
	return "", nativecontrol.ApprovalFrame{}
}
func signedApprovalTurn(frame productiveTaskRPCFrame, thread string) (string, string, error) {
	var notification struct {
		ThreadID string
		Turn     productiveTaskTurn
	}
	if json.Unmarshal(frame.Params, &notification) != nil || notification.ThreadID != thread || !nativequeue.ValidThreadID(notification.Turn.ID) {
		return "", "", errors.New("foreign native turn notification")
	}
	return notification.Turn.ID, notification.Turn.Status, nil
}

func observeSignedApprovalReplay(ctx context.Context, t *testing.T, socket, profile, workspace, thread, turn string, first nativecontrol.ApprovalFrame) (bool, bool) {
	t.Helper()
	replayCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	peer, err := connectProductiveTaskObserver(replayCtx, socket, profile, false)
	if err != nil {
		t.Log("separate replay observer unavailable")
		return false, true
	}
	defer peer.conn.CloseNow()
	peer.request++
	id := peer.request
	data, _ := json.Marshal(map[string]any{"id": id, "method": "thread/resume", "params": map[string]any{"threadId": thread}})
	if err := peer.conn.Write(replayCtx, websocket.MessageText, data); err != nil {
		t.Log("resume observation unconfirmed")
		return false, false
	}
	var confirmed, replayed bool
	for count := 0; count < 64 && (!confirmed || !replayed); count++ {
		frame, meta, err := readSignedApprovalFrame(replayCtx, peer)
		if err != nil {
			t.Log("pending native replay not confirmed within its observation bound")
			return false, confirmed
		}
		if frame.Method == "" && string(frame.ID) == strconv.Itoa(id) {
			var response struct {
				Thread                            productiveTaskThread
				ApprovalPolicy, ApprovalsReviewer string
				Sandbox                           struct {
					Type          string
					NetworkAccess bool
				}
			}
			if frame.Error != nil || json.Unmarshal(frame.Result, &response) != nil {
				t.Log("native replay resume unavailable")
				return false, false
			}
			if response.Thread.ID != thread || !samePath(response.Thread.CWD, workspace) || response.ApprovalPolicy != "on-request" || response.ApprovalsReviewer != "user" || response.Sandbox.Type != "readOnly" || response.Sandbox.NetworkAccess {
				t.Fatal("resume observation changed exact native policy or binding")
			}
			confirmed = true
		}
		if meta.Event == "REQUEST_OBSERVED" {
			if meta.ThreadID != thread || meta.TurnID != turn || meta.RequestID != first.RequestID || meta.PayloadSHA256 != first.PayloadSHA256 || meta.ItemID != first.ItemID || meta.ApprovalID != first.ApprovalID {
				t.Fatal("native replay did not match original request identity")
			}
			replayed = true
		}
	}
	return confirmed && replayed, confirmed
}

// TestSignedInApprovalReadback observes the same live disposable trial when
// the official client's deadline expires before a terminal notification. It
// neither attaches an approval client nor changes the turn.
func TestSignedInApprovalReadback(t *testing.T) {
	root := os.Getenv("AGENT_HARNESS_SIGNED_APPROVAL_READBACK_ROOT")
	if root == "" {
		t.Skip("explicit existing disposable trial readback required")
	}
	thread, turn := os.Getenv("AGENT_HARNESS_SIGNED_APPROVAL_READBACK_THREAD"), os.Getenv("AGENT_HARNESS_SIGNED_APPROVAL_READBACK_TURN")
	profile := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(home, ".codex")
	if containsPath(ordinary, profile) || containsPath(profile, ordinary) || !samePath(filepath.Dir(root), os.TempDir()) || !strings.HasPrefix(filepath.Base(root), "aha-") || requireDirectCoordinatorPath(root) != nil || requireDirectCoordinatorPath(profile) != nil || !nativequeue.ValidThreadID(thread) || !nativequeue.ValidThreadID(turn) {
		t.Fatal("readback requires the exact disposable trial binding")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	seen, err := nativecontrol.InspectProfileTurn(ctx, filepath.Join(root, "s", "a.sock"), filepath.Join(root, "repo"), profile, thread)
	if err != nil || seen.State != nativecontrol.Observed || seen.Thread == nil || seen.Turn == nil || seen.Turn.ID != turn {
		t.Fatalf("exact disposable turn readback unavailable: %+v %v", seen, err)
	}
	t.Logf("signed-in trial same turn=%s thread_status=%s turn_status=%s wait_confirmed=%t flags=%v goal_absent=%t; read-only", seen.Turn.ID, seen.Thread.Status, seen.Turn.Status, seen.WaitConfirmed, seen.Thread.ActiveFlags, seen.Goal == nil)
}

// observedApprovalItem correlates item outcome independently of request clear.
func observedApprovalItem(requests map[string]nativecontrol.ApprovalFrame, itemID string) bool {
	if itemID == "" {
		return false
	}
	for _, request := range requests {
		if request.ItemID == itemID {
			return true
		}
	}
	return false
}

// confirmSignedApprovalTerminal tolerates bounded native readback delay after
// a terminal event without resuming, mutating, or accepting a different turn.
func confirmSignedApprovalTerminal(ctx context.Context, turn, status string, inspect func(context.Context) (nativecontrol.Inspection, error)) (nativecontrol.Inspection, error) {
	if !nativequeue.ValidThreadID(turn) || (status != "completed" && status != "failed" && status != "interrupted") {
		return nativecontrol.Inspection{}, errors.New("exact terminal event is unavailable")
	}
	readCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var last nativecontrol.Inspection
	for {
		seen, err := inspect(readCtx)
		last = seen
		if err == nil && seen.State == nativecontrol.Observed && seen.Turn != nil && seen.Thread != nil {
			if seen.Turn.ID != turn || seen.Goal != nil {
				return seen, errors.New("native terminal readback changed the exact turn or Goal")
			}
			if seen.Turn.Status != status && seen.Turn.Status != "inProgress" {
				return seen, fmt.Errorf("terminal event %s conflicts with observed turn %s", status, seen.Turn.Status)
			}
			if seen.Turn.Status == status && seen.Thread.Status != "active" && !seen.WaitConfirmed && len(seen.Thread.ActiveFlags) == 0 {
				return seen, nil
			}
		}
		select {
		case <-readCtx.Done():
			lastTurn, lastThread := "UNAVAILABLE", "UNAVAILABLE"
			if last.Turn != nil {
				lastTurn = last.Turn.Status
			}
			if last.Thread != nil {
				lastThread = last.Thread.Status
			}
			return last, fmt.Errorf("terminal event=%s, last native turn=%s, thread=%s, wait_confirmed=%t", status, lastTurn, lastThread, last.WaitConfirmed)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestSignedApprovalTerminalReadbackFences(t *testing.T) {
	const turn = "1a111111-1111-4111-8111-111111111111"
	state := func(id, turnStatus, threadStatus string) nativecontrol.Inspection {
		return nativecontrol.Inspection{State: nativecontrol.Observed, Thread: &nativecontrol.ThreadState{Status: threadStatus}, Turn: &nativecontrol.TurnState{ID: id, Status: turnStatus}}
	}
	t.Run("bounded observation lag", func(t *testing.T) {
		calls := 0
		result, err := confirmSignedApprovalTerminal(context.Background(), turn, "completed", func(context.Context) (nativecontrol.Inspection, error) {
			calls++
			if calls == 1 {
				return state(turn, "inProgress", "active"), nil
			}
			return state(turn, "completed", "idle"), nil
		})
		if err != nil || result.Turn.Status != "completed" || calls != 2 {
			t.Fatalf("lagging exact turn not recovered: calls=%d err=%v", calls, err)
		}
	})
	for _, tc := range []struct {
		name, event string
		seen        nativecontrol.Inspection
		wantCalls   int
	}{
		{"missing event", "", state(turn, "completed", "idle"), 0},
		{"foreign turn", "completed", state("2b222222-2222-4222-8222-222222222222", "completed", "idle"), 1},
		{"different terminal outcome", "completed", state(turn, "interrupted", "idle"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			_, err := confirmSignedApprovalTerminal(context.Background(), turn, tc.event, func(context.Context) (nativecontrol.Inspection, error) { calls++; return tc.seen, nil })
			if err == nil || calls != tc.wantCalls {
				t.Fatalf("invalid outcome accepted: calls=%d err=%v", calls, err)
			}
		})
	}
	t.Run("unsettled terminal remains unconfirmed", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		_, err := confirmSignedApprovalTerminal(ctx, turn, "completed", func(context.Context) (nativecontrol.Inspection, error) {
			seen := state(turn, "completed", "active")
			seen.WaitConfirmed = true
			return seen, nil
		})
		if err == nil {
			t.Fatal("terminal readback accepted an active approval wait")
		}
	})
}

func TestSignedApprovalItemRequiresExactNonemptyIdentity(t *testing.T) {
	requests := map[string]nativecontrol.ApprovalFrame{"1": {}, "2": {ItemID: "original-item"}}
	if observedApprovalItem(requests, "") || observedApprovalItem(requests, "other-item") || !observedApprovalItem(requests, "original-item") {
		t.Fatal("item outcome accepted without exact observed identity")
	}
}
