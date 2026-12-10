package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProjectAdapterUsesExactNamespaceForReadback(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows scheduler directory")
	}
	t.Setenv("LOCALAPPDATA", t.TempDir())
	a, err := NewProjectAdapter("thread-1", "project-1")
	if err != nil || a.localAppData == "" || a.localAppData == os.Getenv("LOCALAPPDATA") {
		t.Fatalf("scheduler scope followed the lab environment: %v", err)
	}
	want := filepath.Join(a.localAppData, "CodexAgentScheduler", "agent-harness-project-1")
	a.run = func(_ context.Context, args []string) ([]byte, error) {
		if args[len(args)-2] != "-DataRoot" || args[len(args)-1] != want {
			t.Fatalf("wrong scheduler namespace: %v", args)
		}
		return []byte(`{"ok":true,"schedule":{"id":"sch_1","status":"canceled","revision":1}}`), nil
	}
	if _, err := a.InspectWake(t.Context(), "sch_1"); err != nil {
		t.Fatal(err)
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
	if _, err := a.EnsureWake(context.Background(), TriggerSpec{Instance: "i", Project: "p", Mission: "m", TriggerID: "loop", Generation: 2, Thread: "thread-1", Earliest: now.Add(time.Minute), Expires: now.Add(2 * time.Hour), EveryMinutes: 5}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "-EveryMinutes 5") || !strings.Contains(joined, "run one bounded mission continuation") ||
		!strings.Contains(joined, "confirm this project and mission match the current grant") ||
		!strings.Contains(joined, "coordinator_reconcile at most once") || !strings.Contains(joined, "do not dispatch from this message") {
		t.Fatalf("recurring directive was not bounded: %s", joined)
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
