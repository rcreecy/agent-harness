package scheduler

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProjectAdapterUsesExactNamespaceAcrossWakeLifecycle(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows scheduler directory")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	a, err := NewProjectAdapter("thread-1", "project-1")
	if err != nil || a.localAppData == "" || a.localAppData == os.Getenv("LOCALAPPDATA") {
		t.Fatalf("scheduler scope followed the lab environment: %v", err)
	}
	want := filepath.Join(a.localAppData, "CodexAgentScheduler", "agent-harness-project-1")
	var operations []string
	a.run = func(_ context.Context, args []string) ([]byte, error) {
		if args[len(args)-2] != "-DataRoot" || args[len(args)-1] != want {
			t.Fatalf("wrong scheduler namespace: %v", args)
		}
		operations = append(operations, args[5])
		status := "registered"
		if args[5] == "cancel" {
			status = "canceled"
		}
		return json.Marshal(map[string]any{"ok": true, "schedule": map[string]any{
			"id": "sch_1", "status": status, "revision": 1, "thread": "thread-1", "dedupeKey": "agent-harness/i/loop/1",
		}})
	}
	now := time.Now().UTC()
	spec := TriggerSpec{Instance: "i", Project: "project-1", Mission: "mission", TriggerID: "loop", Thread: "thread-1", Generation: 1,
		Earliest: now.Add(10 * time.Second), Expires: now.Add(time.Hour), EveryMinutes: 1}
	result, err := a.EnsureWake(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Cancel(t.Context(), result.ID, result.Revision); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(operations, []string{"schedule", "status", "cancel"}) {
		t.Fatalf("unexpected scheduler operations: %v", operations)
	}
}

func TestAdapterRequiresExactCancellationConfirmation(t *testing.T) {
	const id, thread = "sch_loop", "thread-1"
	registered := Result{ID: id, Revision: 7, Thread: thread, Status: "registered"}
	canceled := Result{ID: id, Revision: 7, Thread: thread, Status: "canceled"}
	for _, tc := range []struct {
		name       string
		status     Result
		reply      Result
		wantCancel bool
		wantError  bool
	}{
		{"different coordinator", Result{ID: id, Revision: 7, Thread: "thread-2", Status: "registered"}, canceled, false, true},
		{"stale revision", Result{ID: id, Revision: 6, Thread: thread, Status: "registered"}, canceled, false, true},
		{"different result ID", registered, Result{ID: "sch_other", Revision: 7, Thread: thread, Status: "canceled"}, true, true},
		{"different result revision", registered, Result{ID: id, Revision: 8, Thread: thread, Status: "canceled"}, true, true},
		{"different result coordinator", registered, Result{ID: id, Revision: 7, Thread: "thread-2", Status: "canceled"}, true, true},
		{"unconfirmed result", registered, Result{ID: id, Revision: 7, Thread: thread, Status: "cancel_requested"}, true, true},
		{"already canceled", canceled, Result{}, false, false},
		{"exact cancellation", registered, canceled, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var canceledCall bool
			a := NewVerifiedAdapter(thread)
			a.run = func(_ context.Context, args []string) ([]byte, error) {
				result := tc.status
				switch args[5] {
				case "status":
				case "cancel":
					if canceledCall {
						t.Fatal("a cancellation call was sent twice")
					}
					canceledCall, result = true, tc.reply
				default:
					t.Fatalf("unexpected scheduler operation %q", args[5])
				}
				return json.Marshal(map[string]any{"ok": true, "schedule": result})
			}
			result, err := a.Cancel(t.Context(), id, 7)
			if (err != nil) != tc.wantError || canceledCall != tc.wantCancel || (!tc.wantError && result.Status != "canceled") {
				t.Fatalf("unexpected cancellation result: %+v, sent=%t, err=%v", result, canceledCall, err)
			}
		})
	}
}

func TestAdapterEmitsFixedDirective(t *testing.T) {
	var got []string
	a := Adapter{run: func(_ context.Context, args []string) ([]byte, error) {
		got = args
		return []byte(`{"ok":true,"schedule":{"id":"sch_1","status":"registered","revision":1,"deliveryState":"not_due"}}`), nil
	}, coordinator: "thread-1", verified: true}
	now := time.Now().UTC()
	r, err := a.EnsureWake(context.Background(), TriggerSpec{Instance: "i", Project: "p", Mission: "m", TriggerID: "t", Generation: 2, Thread: "thread-1", Earliest: now.Add(time.Minute), Expires: now.Add(2 * time.Hour)})
	if err != nil || r.ID != "sch_1" {
		t.Fatalf("ensure failed: %#v %v", r, err)
	}
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "-DedupeKey agent-harness/i/t/2") || !strings.Contains(joined, "kind=RECONCILE_WAKE") || strings.Contains(joined, "dispatch from this message") == false {
		t.Fatalf("unsafe or incomplete directive: %s", joined)
	}
}

func TestActivationWakeRequestsFreshReadbackAndMarker(t *testing.T) {
	d := directive(TriggerSpec{Instance: "lab", Project: "project-1", Mission: "activation-canary", TriggerID: "wake-1", Generation: 1})
	for _, want := range []string{"project_status once", "project_id matches this wake", "activation_mode is CANARY", "AGENT_HARNESS_CANARY_OK", "do not dispatch"} {
		if !strings.Contains(d, want) {
			t.Fatalf("activation wake omitted %q: %s", want, d)
		}
	}
}

func TestAdapterEmitsBoundedRecurringInterval(t *testing.T) {
	var got []string
	maxID := strings.Repeat("a", 128)
	a := Adapter{run: func(_ context.Context, args []string) ([]byte, error) {
		got = args
		idx := slices.Index(args, "-DedupeKey")
		if idx < 0 || idx+1 >= len(args) || len(args[idx+1]) > maxDedupeKey {
			t.Fatalf("recurring wake exceeded the installed scheduler key limit: %v", args)
		}
		return json.Marshal(map[string]any{"ok": true, "schedule": map[string]any{
			"id": "sch_loop", "status": "registered", "revision": 1, "thread": maxID, "dedupeKey": args[idx+1],
		}})
	}, coordinator: "thread-1", verified: true}
	now := time.Now().UTC()
	spec := TriggerSpec{Instance: maxID, Project: maxID, Mission: maxID, TriggerID: maxID, Generation: math.MaxInt, Thread: maxID,
		Earliest: now.Add(time.Minute), Expires: now.Add(2 * time.Hour), EveryMinutes: 5}
	if _, err := a.EnsureWake(context.Background(), spec); err == nil || len(got) != 0 {
		t.Fatal("recurring wake accepted a different coordinator")
	}
	a.coordinator = maxID
	if _, err := a.EnsureWake(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	message := slices.Index(got, "-Message")
	if message < 0 || message+1 >= len(got) || len(got[message+1]) > 2000 {
		t.Fatal("recurring directive exceeded the reviewed scheduler's message limit")
	}
	wake := got[message+1]
	if interval := slices.Index(got, "-EveryMinutes"); interval < 0 || interval+1 >= len(got) || got[interval+1] != "5" {
		t.Fatalf("unexpected recurring interval: %v", got)
	}
	for _, want := range []string{
		"Read coordinator_context. Require matching project and mission, available=true, mutations_available=true and an unpaused mission",
		"Use current grant_version from context",
		"One mutation, or at most six prepare/launch actions (one of each per independent READY task)",
		"Recheck context, authority, slot/workspace/provision limits before each; stop on uncertainty or refusal",
		"Recover start_receipt_unconfirmed by reservation_id with coordinator_recover_fresh_execution",
		"resume_unclaimed only for the exact launch with a true hint in recent_worker_requests[].unclaimed_fresh",
		"fresh_work to preserve, settle, prepare or launch a pinned READY task",
		"archive one archive_required reservation via coordinator_retire_completed_managed_writer (cleanup_workspace:false) or coordinator_retire_reviewer",
		"coordinator_workspace_cleanup_preview before versioned removal",
		"If delegated and mission_progress.completion_state is READY with cleanup settled, call coordinator_mission_complete with mission_version",
		"Use coordinator_reconcile for delegated legacy work only if fresh_work is absent or NONE",
		"Reuse IDs for replay",
		"Report native approvals and protected decisions",
		"Never resend an uncertain effect",
		"current-grant coordinator tools only; never send direct worker messages",
	} {
		if !strings.Contains(wake, want) {
			t.Fatalf("recurring directive omitted %q: %s", want, wake)
		}
	}
	if strings.Contains(wake, "do not dispatch from this message") {
		t.Fatal("recurring wake contradicted the delegated task launch instruction")
	}
	changed := spec
	changed.Generation--
	if dedupe(spec) == dedupe(changed) || !strings.HasPrefix(dedupe(spec), "agent-harness/sha256/") {
		t.Fatal("a long deduplication key must retain the trigger generation")
	}
}

func TestAdapterRejectsUnconfirmedRegistration(t *testing.T) {
	now := time.Now().UTC()
	spec := TriggerSpec{Instance: "lab", Project: "p", Mission: "m", TriggerID: "loop", Thread: "thread-1",
		Generation: 2, Earliest: now.Add(time.Minute), Expires: now.Add(time.Hour), EveryMinutes: 1}
	for _, tc := range []struct{ name, id, state, thread, key string }{
		{"wrong thread", "sch_1", "registered", "thread-2", dedupe(spec)},
		{"wrong key", "sch_1", "registered", spec.Thread, "unrelated"},
		{"missing key", "sch_1", "registered", spec.Thread, ""},
		{"unconfirmed state", "sch_1", "registration_unknown", spec.Thread, dedupe(spec)},
		{"invalid id", "\\other", "registered", spec.Thread, dedupe(spec)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			a := Adapter{verified: true, coordinator: spec.Thread, run: func(_ context.Context, _ []string) ([]byte, error) {
				calls++
				return json.Marshal(map[string]any{"ok": true, "schedule": map[string]any{
					"id": tc.id, "status": tc.state, "revision": 1, "thread": tc.thread, "dedupeKey": tc.key,
				}})
			}}
			result, err := a.EnsureWake(t.Context(), spec)
			if err == nil || calls != 1 || result.ID != tc.id {
				t.Fatalf("registration should remain unconfirmed after one attempt: %+v, %v, calls %d", result, err, calls)
			}
		})
	}
}

func TestAdapterDisabledAndValidation(t *testing.T) {
	a := NewAdapter()
	now := time.Now().UTC()
	if _, err := a.EnsureWake(context.Background(), TriggerSpec{Instance: "i", Project: "p", Mission: "m", TriggerID: "t", Generation: 1, Thread: "thread", Earliest: now, Expires: now.Add(time.Hour)}); err == nil {
		t.Fatal("disabled adapter invoked")
	}
	if _, err := a.EnsureWake(context.Background(), TriggerSpec{Instance: "i/bad", Project: "p", Mission: "m", TriggerID: "t", Generation: 1, Thread: "thread", Earliest: now, Expires: now.Add(time.Hour)}); err == nil {
		t.Fatal("invalid trigger accepted")
	}
}
