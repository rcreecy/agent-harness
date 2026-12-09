package scheduler

import (
	"context"
	"strings"
	"testing"
	"time"
)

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
