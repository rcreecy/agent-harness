package scheduler

import (
	"context"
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
		return []byte(`{"ok":true,"schedule":{"id":"sch_1","status":"registered","revision":1}}`), nil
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
	a := Adapter{run: func(_ context.Context, args []string) ([]byte, error) {
		got = args
		return []byte(`{"ok":true,"schedule":{"id":"sch_loop","status":"registered","revision":1,"deliveryState":"not_due"}}`), nil
	}, coordinator: "thread-1", verified: true}
	now := time.Now().UTC()
	maxID := strings.Repeat("a", 128)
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
		"Read coordinator_context and confirm this project and mission match the current grant",
		"Stop if available=false, mutations_available=false, or the mission is paused",
		"Take at most one delegated mutation",
		"Recover start_receipt_unconfirmed by reservation_id with coordinator_recover_fresh_execution",
		"resume_unclaimed only with the exact launch and a true hint in recent_worker_requests[].unclaimed_fresh",
		"fresh_work to preserve output, settle review, prepare a workspace or launch one pinned READY task",
		"archive one archive_required reservation via coordinator_retire_completed_managed_writer with cleanup_workspace:false or coordinator_retire_reviewer if delegated",
		"coordinator_workspace_cleanup_preview before one delegated removal at its exact version",
		"mission_completion_delegated and mission_progress.completion_state is READY, use coordinator_mission_complete with mission_version after checking remaining cleanup",
		"Use coordinator_reconcile for legacy work only if delegated and fresh_work is absent or NONE",
		"Reuse original IDs for replay and distinct IDs for new requests",
		"Leave native approvals and protected decisions to the operator and report them",
		"Never resend an uncertain effect",
		"do not dispatch from this message",
	} {
		if !strings.Contains(wake, want) {
			t.Fatalf("recurring directive omitted %q: %s", want, wake)
		}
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
