package scheduler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxCommandOutput = 128 << 10
	maxDedupeKey     = 128
)

type cappedBuffer struct {
	bytes.Buffer
	overflow bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.Len() < maxCommandOutput {
		remaining := maxCommandOutput - b.Len()
		if len(p) > remaining {
			_, _ = b.Buffer.Write(p[:remaining])
			b.overflow = true
			return len(p), nil
		}
		return b.Buffer.Write(p)
	}
	b.overflow = true
	return len(p), nil
}

type TriggerSpec struct {
	Instance     string
	Project      string
	Mission      string
	TriggerID    string
	Generation   int
	Thread       string
	Earliest     time.Time
	Expires      time.Time
	EveryMinutes int
}

type Result struct {
	ID              string `json:"id,omitempty"`
	Status          string `json:"status,omitempty"`
	DeliveryState   string `json:"deliveryState,omitempty"`
	Revision        int    `json:"revision,omitempty"`
	Thread          string `json:"thread,omitempty"`
	QueuedMessageID string `json:"queuedMessageId,omitempty"`
	Raw             string `json:"raw,omitempty"`
	dedupeKey       string
}

type CommandRunner func(context.Context, []string) ([]byte, error)

type Adapter struct {
	run          CommandRunner
	coordinator  string
	verified     bool
	localAppData string
	dataRoot     string
}

const approvedScriptPath = `C:\tools\agent-scheduler\agent-scheduler.ps1`

func NewAdapter() Adapter { return Adapter{} }

// NewVerifiedAdapter enables the reviewed fixed-path adapter for an approved
// coordinator. It does not create a scheduler registration by itself.
func NewVerifiedAdapter(coordinator string) Adapter {
	return Adapter{coordinator: coordinator, verified: coordinator != ""}
}

// NewProjectAdapter isolates scheduler records under the actual user profile,
// independently of any process-local Harness installation directory.
func NewProjectAdapter(coordinator, project string) (Adapter, error) {
	if !validID(project) || project == "." || project == ".." {
		return Adapter{}, errors.New("invalid scheduler project namespace")
	}
	root, err := schedulerLocalAppData()
	if err != nil {
		return Adapter{}, err
	}
	a := NewVerifiedAdapter(coordinator)
	a.localAppData = root
	a.dataRoot = filepath.Join(root, "CodexAgentScheduler", "agent-harness-"+project)
	return a, nil
}

func (a Adapter) EnsureWake(ctx context.Context, spec TriggerSpec) (Result, error) {
	if err := validate(spec); err != nil {
		return Result{}, err
	}
	if !a.verified || a.coordinator == "" {
		return Result{}, errors.New("scheduler adapter disabled: verified reuse gate is missing")
	}
	if spec.Thread != a.coordinator {
		return Result{}, errors.New("trigger target is not the enrolled coordinator")
	}
	key := dedupe(spec)
	args := []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", approvedScriptPath, "schedule", "-Thread", spec.Thread, "-At", spec.Earliest.UTC().Format(time.RFC3339Nano), "-Expires", spec.Expires.UTC().Format(time.RFC3339Nano), "-EveryMinutes", fmt.Sprint(spec.EveryMinutes), "-DedupeKey", key, "-Message", directive(spec)}
	result, err := a.invoke(ctx, args)
	// A recurring caller retains its intent on an unconfirmed reply.
	if err == nil && spec.EveryMinutes > 0 && (!validID(result.ID) || result.Status != "registered" || result.Thread != spec.Thread || result.dedupeKey != key) {
		err = errors.New("scheduler registration did not confirm the requested wake")
	}
	return result, err
}

func (a Adapter) InspectWake(ctx context.Context, registrationID string) (Result, error) {
	if !validID(registrationID) || !a.verified {
		return Result{}, errors.New("scheduler adapter disabled or invalid registration")
	}
	result, err := a.invoke(ctx, []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", approvedScriptPath, "status", "-Id", registrationID})
	if err != nil {
		return Result{}, err
	}
	if result.ID != registrationID || result.Revision < 1 {
		return Result{}, errors.New("scheduler readback identity or revision mismatch")
	}
	return result, nil
}

func (a Adapter) Cancel(ctx context.Context, registrationID string, expectedRevision int) (Result, error) {
	if !validID(registrationID) || expectedRevision < 1 {
		return Result{}, errors.New("invalid scheduler cancellation fence")
	}
	current, err := a.InspectWake(ctx, registrationID)
	if err != nil {
		return Result{}, err
	}
	if current.Revision != expectedRevision {
		return Result{}, errors.New("stale scheduler revision")
	}
	if current.Thread != a.coordinator {
		return current, errors.New("scheduler wake does not match the enrolled coordinator")
	}
	if current.Status == "canceled" {
		return current, nil
	}
	result, err := a.invoke(ctx, []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-File", approvedScriptPath, "cancel", "-Id", registrationID, "-Revision", fmt.Sprint(expectedRevision)})
	if err == nil && (result.ID != registrationID || result.Revision != expectedRevision || result.Thread != a.coordinator || result.Status != "canceled") {
		err = errors.New("scheduler cancellation did not confirm the requested wake")
	}
	return result, err
}

func (a Adapter) invoke(ctx context.Context, args []string) (Result, error) {
	if a.dataRoot != "" {
		args = append(args, "-DataRoot", a.dataRoot)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	runner := a.run
	if runner == nil {
		runner = func(ctx context.Context, args []string) ([]byte, error) {
			cmd := exec.CommandContext(ctx, "powershell.exe", args...)
			if a.localAppData != "" {
				cmd.Env = append(cmd.Environ(), "LOCALAPPDATA="+a.localAppData)
			}
			var output cappedBuffer
			cmd.Stdout = &output
			cmd.Stderr = &output
			err := cmd.Run()
			if output.overflow {
				return output.Bytes(), errors.New("scheduler output exceeded bound")
			}
			return output.Bytes(), err
		}
	}
	data, err := runner(ctx, args)
	if err != nil {
		return Result{Raw: string(data)}, err
	}
	var envelope struct {
		OK       bool `json:"ok"`
		Schedule struct {
			ID              string `json:"id"`
			Status          string `json:"status"`
			DeliveryState   string `json:"deliveryState"`
			Revision        int    `json:"revision"`
			Thread          string `json:"thread"`
			QueuedMessageID string `json:"queuedMessageId"`
			DedupeKey       string `json:"dedupeKey"`
		} `json:"schedule"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return Result{Raw: string(data)}, fmt.Errorf("scheduler returned invalid JSON: %w", err)
	}
	if !envelope.OK || envelope.Schedule.ID == "" || envelope.Schedule.Status == "" || envelope.Schedule.Revision < 1 {
		return Result{Raw: string(data)}, errors.New("scheduler rejected request")
	}
	return Result{ID: envelope.Schedule.ID, Status: envelope.Schedule.Status, DeliveryState: envelope.Schedule.DeliveryState, Revision: envelope.Schedule.Revision,
		Thread: envelope.Schedule.Thread, QueuedMessageID: envelope.Schedule.QueuedMessageID, Raw: string(data), dedupeKey: envelope.Schedule.DedupeKey}, nil
}

func validate(s TriggerSpec) error {
	for name, value := range map[string]string{"instance": s.Instance, "project": s.Project, "mission": s.Mission, "trigger": s.TriggerID, "thread": s.Thread} {
		if !validID(value) {
			return fmt.Errorf("invalid %s", name)
		}
	}
	if s.Generation < 1 || s.Earliest.IsZero() || s.Expires.IsZero() || !s.Expires.After(s.Earliest) || s.EveryMinutes < 0 || s.EveryMinutes > 1440 {
		return errors.New("invalid generation or trigger window")
	}
	if s.Expires.Sub(s.Earliest) > 7*24*time.Hour {
		return errors.New("trigger window exceeds scheduler lease bound")
	}
	return nil
}

func validID(v string) bool {
	if v == "" || len(v) > 128 || strings.ContainsAny(v, "\r\n\\/\x00") {
		return false
	}
	for _, r := range v {
		if !(r == '-' || r == '_' || r == '.' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}
func dedupe(s TriggerSpec) string {
	key := "agent-harness/" + s.Instance + "/" + s.TriggerID + "/" + fmt.Sprint(s.Generation)
	if len(key) <= maxDedupeKey {
		return key
	}
	return fmt.Sprintf("agent-harness/sha256/%x", sha256.Sum256([]byte(key)))
}
func directive(s TriggerSpec) string {
	next := "reconcile current authoritative state once"
	boundary := ";do not dispatch from this message"
	if s.Mission == "activation-canary" && s.EveryMinutes == 0 {
		next = "call Agent Harness project_status once; if the returned project_id matches this wake and activation_mode is CANARY, reply AGENT_HARNESS_CANARY_OK and report the mode; otherwise report the observed result"
	} else if s.EveryMinutes > 0 {
		boundary = ";current-grant coordinator tools only; never send direct worker messages"
		next = "Read coordinator_context. Require matching project and mission, available=true, mutations_available=true and an unpaused mission. " +
			"Use current grant_version from context. " +
			"Read coordinator_native_assignments if available. One mutation, or at most six prepare/launch actions (one of each per independent READY task). Recheck context, authority, slot/workspace/provision limits before each; stop on uncertainty or refusal. " +
			"Recover start_receipt_unconfirmed by reservation_id with coordinator_recover_fresh_execution. Use resume_unclaimed only for the exact launch with a true hint in recent_worker_requests[].unclaimed_fresh. Use handoffs and fresh_work to preserve, settle, prepare or launch a pinned READY task. " +
			"If delegated, archive one archive_required reservation via coordinator_retire_completed_managed_writer (cleanup_workspace:false) or coordinator_retire_reviewer. " +
			"Require coordinator_workspace_cleanup_preview before versioned removal. Report custody blockers. " +
			"If delegated and mission_progress.completion_state is READY with cleanup settled, call coordinator_mission_complete with mission_version. " +
			"Use coordinator_reconcile for delegated legacy work only if fresh_work is absent or NONE. Reuse IDs for replay. Report native approvals and protected decisions. Never resend an uncertain effect"
	}
	return "AGENT-HARNESS v1;kind=RECONCILE_WAKE;instance=" + s.Instance + ";project=" + s.Project + ";mission=" + s.Mission + ";trigger=" + s.TriggerID + ";generation=" + fmt.Sprint(s.Generation) + ";next=" + next + boundary
}
