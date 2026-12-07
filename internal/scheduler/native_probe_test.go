package scheduler

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestNativeWakeDisposable(t *testing.T) {
	thread := os.Getenv("AGENT_HARNESS_NATIVE_THREAD")
	if thread == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_THREAD for the approved disposable native probe")
	}
	a := Adapter{coordinator: thread, verified: true}
	now := time.Now().UTC()
	r, err := a.EnsureWake(context.Background(), TriggerSpec{Instance: "native-lab", Project: "native-lab", Mission: "native-lab", TriggerID: "native-wake-1", Generation: 1, Thread: thread, Earliest: now.Add(15 * time.Second), Expires: now.Add(2 * time.Minute)})
	if err != nil {
		t.Fatalf("%v raw=%s", err, r.Raw)
	}
	t.Logf("registration id=%s revision=%d status=%s", r.ID, r.Revision, r.Status)
	t.Cleanup(func() { _, _ = a.Cancel(context.Background(), r.ID, r.Revision) })
	time.Sleep(30 * time.Second)
	status, err := a.InspectWake(context.Background(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("post-due status=%s delivery=%s revision=%d", status.Status, status.DeliveryState, status.Revision)
	if status.Status != "submitted_unknown" && status.Status != "completed_unknown" {
		t.Fatalf("unexpected delivery status: %#v", status)
	}
}
