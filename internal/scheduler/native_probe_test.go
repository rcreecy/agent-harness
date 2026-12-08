package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type disposableProbeManifest struct {
	ProjectID          string `json:"project_id"`
	ProjectRoot        string `json:"project_root"`
	Profile            string `json:"profile"`
	CoordinatorSession string `json:"coordinator_session"`
}

func TestNativeWakeDisposable(t *testing.T) {
	target := nativeProbeTarget(t)
	a := Adapter{coordinator: target.Thread, verified: true}
	now := time.Now().UTC()
	r, err := a.EnsureWake(context.Background(), TriggerSpec{Instance: "native-lab", Project: target.ProjectID, Mission: "native-lab", TriggerID: "native-wake-1", Generation: 1, Thread: target.Thread, Earliest: now.Add(15 * time.Second), Expires: now.Add(2 * time.Minute)})
	if err != nil {
		t.Fatalf("%v raw=%s", err, r.Raw)
	}
	t.Logf("registration id=%s revision=%d status=%s", r.ID, r.Revision, r.Status)
	t.Cleanup(func() { _, _ = a.Cancel(context.Background(), r.ID, r.Revision) })
	status := waitForTerminal(t, a, r.ID)
	t.Logf("post-due status=%s delivery=%s revision=%d", status.Status, status.DeliveryState, status.Revision)
	if status.Status != "submitted_unknown" && status.Status != "completed_unknown" {
		t.Fatalf("unexpected delivery status: %#v", status)
	}
}

func TestNativeWakeCancelAndAdapterRestart(t *testing.T) {
	target := nativeProbeTarget(t)
	now := time.Now().UTC()
	spec := TriggerSpec{Instance: "native-lab", Project: target.ProjectID, Mission: "native-lab", TriggerID: "native-restart-1", Generation: 1, Thread: target.Thread, Earliest: now.Add(15 * time.Second), Expires: now.Add(2 * time.Minute)}
	first := NewVerifiedAdapter(target.Thread)
	r1, err := first.EnsureWake(context.Background(), spec)
	if err != nil {
		t.Fatalf("initial registration: %v raw=%s", err, r1.Raw)
	}
	second := NewVerifiedAdapter(target.Thread)
	r2, err := second.EnsureWake(context.Background(), spec)
	if err != nil {
		t.Fatalf("replacement registration after adapter restart: %v raw=%s", err, r2.Raw)
	}
	if r1.ID != r2.ID || r2.Revision <= r1.Revision {
		t.Fatalf("deduplicated restart did not advance the same registration: first=%#v second=%#v", r1, r2)
	}
	if _, err := second.Cancel(context.Background(), r2.ID, r2.Revision); err != nil {
		t.Fatalf("cancellation: %v", err)
	}
	canceled, err := second.InspectWake(context.Background(), r2.ID)
	if err != nil {
		t.Fatalf("cancellation readback: %v", err)
	}
	if canceled.Status != "canceled" {
		t.Fatalf("canceled registration had unexpected status: %#v", canceled)
	}

	finalSpec := spec
	finalSpec.TriggerID = "native-restart-2"
	finalSpec.Earliest = time.Now().UTC().Add(15 * time.Second)
	finalSpec.Expires = time.Now().UTC().Add(2 * time.Minute)
	r3, err := second.EnsureWake(context.Background(), finalSpec)
	if err != nil {
		t.Fatalf("re-registration after cancellation: %v raw=%s", err, r3.Raw)
	}
	t.Cleanup(func() { _, _ = second.Cancel(context.Background(), r3.ID, r3.Revision) })
	status := waitForTerminal(t, second, r3.ID)
	if status.Status != "submitted_unknown" && status.Status != "completed_unknown" {
		t.Fatalf("unexpected restarted registration status: %#v", status)
	}
}

type disposableProbeTarget struct {
	ProjectID string
	Thread    string
}

func nativeProbeTarget(t *testing.T) disposableProbeTarget {
	t.Helper()
	manifestPath := os.Getenv("AGENT_HARNESS_NATIVE_MANIFEST")
	if manifestPath == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_MANIFEST to an explicitly disposable manifest")
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Skipf("read disposable native manifest: %v", err)
	}
	var manifest disposableProbeManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Skipf("parse disposable native manifest: %v", err)
	}
	thread := os.Getenv("AGENT_HARNESS_NATIVE_THREAD")
	if thread == "" {
		t.Skip("set AGENT_HARNESS_NATIVE_THREAD for the approved disposable native probe")
	}
	if manifest.ProjectID == "" || manifest.CoordinatorSession != thread || (manifest.Profile != "dogfood" && manifest.Profile != "disposable") || strings.EqualFold(filepath.Base(filepath.Clean(manifest.ProjectRoot)), "winbin-mcp") {
		t.Skip("native manifest is not an explicitly disposable target bound to the supplied session")
	}
	return disposableProbeTarget{ProjectID: manifest.ProjectID, Thread: thread}
}

func waitForTerminal(t *testing.T, adapter Adapter, registrationID string) Result {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var last Result
	for time.Now().Before(deadline) {
		status, err := adapter.InspectWake(context.Background(), registrationID)
		if err != nil {
			t.Fatalf("scheduler readback: %v", err)
		}
		last = status
		if status.Status == "submitted_unknown" || status.Status == "completed_unknown" {
			return status
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("scheduler wake did not reach a terminal delivery state: %#v", last)
	return Result{}
}
