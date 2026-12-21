package activation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/scheduler"
	"agent-harness/internal/store"
)

const manifestVersion = 1
const approvedSchedulerScript = `C:\tools\agent-scheduler\agent-scheduler.ps1`
const maxHealthOutput = 64 << 10

type boundedOutput struct {
	bytes.Buffer
	overflow bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if b.Len() < maxHealthOutput {
		remaining := maxHealthOutput - b.Len()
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

type Manifest struct {
	SchemaVersion           int      `json:"schema_version"`
	ProjectID               string   `json:"project_id"`
	ProjectRoot             string   `json:"project_root"`
	Profile                 string   `json:"profile"`
	StateRoot               string   `json:"state_root"`
	ArtifactRoot            string   `json:"artifact_root"`
	CoordinatorSession      string   `json:"coordinator_session,omitempty"`
	StableWorkspaceAnchor   string   `json:"stable_workspace_anchor,omitempty"`
	ApprovedSessions        []string `json:"approved_sessions"`
	RollbackOwner           string   `json:"rollback_owner,omitempty"`
	DispatchMode            string   `json:"dispatch_mode"`
	Autostart               bool     `json:"autostart"`
	NativeDelivery          string   `json:"native_delivery,omitempty"`
	Scheduler               string   `json:"scheduler,omitempty"`
	CanaryVerified          bool     `json:"canary_verified"`
	CanaryScheduleID        string   `json:"canary_schedule_id,omitempty"`
	CanaryProjectNamespace  bool     `json:"canary_project_namespace,omitempty"`
	CanaryNamespacePinned   bool     `json:"canary_namespace_pinned,omitempty"`
	CanaryEvidence          string   `json:"canary_evidence,omitempty"`
	TaskCanaryTaskID        string   `json:"task_canary_task_id,omitempty"`
	TaskCanaryAssignID      string   `json:"task_canary_assignment_id,omitempty"`
	TaskCanaryOutboxID      string   `json:"task_canary_outbox_id,omitempty"`
	TaskCanaryQueueID       string   `json:"task_canary_queue_id,omitempty"`
	TaskCanaryWakeID        string   `json:"task_canary_wake_id,omitempty"`
	TaskCanaryVerified      bool     `json:"task_canary_verified"`
	LoopScheduleID          string   `json:"loop_schedule_id,omitempty"`
	LoopScheduleRevision    int      `json:"loop_schedule_revision,omitempty"`
	LoopProjectNamespace    bool     `json:"loop_project_namespace,omitempty"`
	LoopRegistrationPending bool     `json:"loop_registration_pending,omitempty"`
	LoopMissionID           string   `json:"loop_mission_id,omitempty"`
	LoopEveryMinutes        int      `json:"loop_every_minutes,omitempty"`
	LoopExpiresAt           string   `json:"loop_expires_at,omitempty"`
	PolicyVersion           int      `json:"policy_version"`
	Revision                int      `json:"revision"`
	UpdatedAt               string   `json:"updated_at"`
}

type Enrollment struct {
	SchemaVersion int    `json:"schema_version"`
	Code          string `json:"code"`
	ProjectID     string `json:"project_id"`
	SessionID     string `json:"session_id"`
	Role          string `json:"role"`
	Status        string `json:"status"`
	ExpiresAt     string `json:"expires_at"`
	CreatedAt     string `json:"created_at"`
}

type PreflightCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}

type Preflight struct {
	ProjectID string           `json:"project_id"`
	Mode      string           `json:"mode"`
	Checks    []PreflightCheck `json:"checks"`
	Ready     bool             `json:"ready"`
}

type BootstrapResult struct {
	Manifest   Manifest `json:"manifest"`
	ConfigPath string   `json:"config_path"`
	Config     string   `json:"config_status"`
}

func Setup(projectRoot, profile string) (Manifest, error) {
	if profile == "" {
		profile = "dogfood"
	}
	root, err := canonicalRoot(projectRoot)
	if err != nil {
		return Manifest{}, err
	}
	key := filepath.Base(root)
	if key == "." || key == string(filepath.Separator) || key == "" {
		return Manifest{}, errors.New("project root has no usable directory name")
	}
	stateRoot := filepath.Join(os.Getenv("LOCALAPPDATA"), "AgentHarness", "instances", key)
	if os.Getenv("LOCALAPPDATA") == "" {
		stateRoot = filepath.Join(os.TempDir(), "AgentHarness", "instances", key)
	}
	artifactRoot := filepath.Join(filepath.Dir(stateRoot), "..", "artifacts", key)
	stateRoot, _ = filepath.Abs(stateRoot)
	artifactRoot, _ = filepath.Abs(artifactRoot)
	if err := os.MkdirAll(stateRoot, 0700); err != nil {
		return Manifest{}, err
	}
	if err := os.MkdirAll(artifactRoot, 0700); err != nil {
		return Manifest{}, err
	}
	path := filepath.Join(stateRoot, "manifest.json")
	if existing, err := readManifest(path); err == nil {
		if !samePath(existing.ProjectRoot, root) {
			return Manifest{}, errors.New("project root conflicts with existing registration")
		}
		return existing, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return Manifest{}, err
	}
	m := Manifest{SchemaVersion: manifestVersion, ProjectID: newUUID(), ProjectRoot: root, Profile: profile, StateRoot: stateRoot, ArtifactRoot: artifactRoot, ApprovedSessions: []string{}, DispatchMode: "MANUAL", PolicyVersion: 1, Revision: 1, UpdatedAt: now()}
	if err := writeManifest(path, m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

func Bootstrap(projectRoot, profile string) (BootstrapResult, error) {
	m, err := Setup(projectRoot, profile)
	if err != nil {
		return BootstrapResult{}, err
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return BootstrapResult{}, err
	}
	if err := db.Close(); err != nil {
		return BootstrapResult{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return BootstrapResult{}, err
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return BootstrapResult{}, err
	}
	configDir := filepath.Join(m.ProjectRoot, ".codex")
	configPath := filepath.Join(configDir, "config.toml")
	config := fmt.Sprintf("[mcp_servers.agent_harness]\ncommand = %q\nargs = [\"mcp\", \"--project\", \"%s\", \"--db\", %q]\ncwd = %q\n", executable, m.ProjectID, filepath.Join(m.StateRoot, "agent-harness.db"), filepath.Dir(executable))
	if existing, err := os.ReadFile(configPath); err == nil {
		if string(existing) != config {
			return BootstrapResult{}, errors.New("project MCP configuration exists and differs; refusing to overwrite")
		}
		return BootstrapResult{Manifest: m, ConfigPath: configPath, Config: "EXISTS"}, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return BootstrapResult{}, err
	}
	if err := os.MkdirAll(configDir, 0700); err != nil {
		return BootstrapResult{}, err
	}
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		return BootstrapResult{}, err
	}
	return BootstrapResult{Manifest: m, ConfigPath: configPath, Config: "CREATED"}, nil
}

func Load(projectRoot string) (Manifest, error) {
	root, err := canonicalRoot(projectRoot)
	if err != nil {
		return Manifest{}, err
	}
	key := filepath.Base(root)
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	m, err := readManifest(filepath.Join(base, "AgentHarness", "instances", key, "manifest.json"))
	if err != nil {
		return Manifest{}, err
	}
	if !samePath(m.ProjectRoot, root) {
		return Manifest{}, errors.New("manifest project root does not match requested root")
	}
	dbPath := filepath.Join(m.StateRoot, "agent-harness.db")
	if _, statErr := os.Stat(dbPath); statErr == nil {
		db, openErr := store.Open(dbPath)
		if openErr != nil {
			return Manifest{}, openErr
		}
		mode, modeErr := db.RuntimeDispatchMode()
		closeErr := db.Close()
		if modeErr != nil {
			return Manifest{}, modeErr
		}
		if closeErr != nil {
			return Manifest{}, closeErr
		}
		if mode == "PAUSED" {
			m.DispatchMode = "PAUSED"
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Manifest{}, statErr
	}
	return m, nil
}

func SetRollbackAuthority(m Manifest, owner, procedure string) (Manifest, error) {
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(procedure) == "" {
		return m, errors.New("rollback owner and procedure are required")
	}
	m.RollbackOwner = strings.TrimSpace(owner) + ";procedure=" + strings.TrimSpace(procedure)
	return persistActivationEdit(m)
}

func persistActivationEdit(m Manifest) (Manifest, error) {
	path := filepath.Join(m.StateRoot, "manifest.json")
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	defer db.Close()
	err = db.WithDispatchLock(func() error {
		if _, err := currentActivationManifest(path, m); err != nil {
			return err
		}
		m.Revision++
		m.UpdatedAt = now()
		return writeManifest(path, m)
	})
	return m, err
}

func currentActivationManifest(path string, expected Manifest) (Manifest, error) {
	current, err := readManifest(path)
	if err != nil {
		return Manifest{}, err
	}
	if current.ProjectID != expected.ProjectID || current.Revision != expected.Revision || current.CoordinatorSession != expected.CoordinatorSession {
		return Manifest{}, errors.New("activation manifest changed; reload its current state")
	}
	return current, nil
}

func SelfEnroll(m Manifest, sessionID, role string) (Enrollment, error) {
	if strings.TrimSpace(sessionID) == "" {
		return Enrollment{}, errors.New("observed native session is required")
	}
	var err error
	role, err = core.NormalizeRole(role)
	if err != nil {
		return Enrollment{}, err
	}
	code := randomCode()
	e := Enrollment{SchemaVersion: 1, Code: code, ProjectID: m.ProjectID, SessionID: sessionID, Role: role, Status: "PENDING", ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339Nano), CreatedAt: now()}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return Enrollment{}, err
	}
	defer db.Close()
	return e, db.WithDispatchLock(func() error { return writeEnrollment(m, e) })
}

func Approve(m Manifest, code string) (Manifest, Enrollment, error) {
	return ApproveWithStableWorkspace(m, code, false)
}

func ApproveWithStableWorkspace(m Manifest, code string, preserve bool) (Manifest, Enrollment, error) {
	return approveEnrollment(m, code, preserve, func(ctx context.Context, current Manifest, coordinator, id string) (scheduler.Result, error) {
		adapter, err := activationCanaryAdapter(current, coordinator)
		if err != nil {
			return scheduler.Result{}, err
		}
		return adapter.InspectWake(ctx, id)
	}, nativecontrol.Inspect)
}

func approveEnrollment(m Manifest, code string, preserve bool, inspectWake func(context.Context, Manifest, string, string) (scheduler.Result, error), inspectNative func(context.Context, string, string, string) (nativecontrol.Inspection, error)) (Manifest, Enrollment, error) {
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, Enrollment{}, err
	}
	defer db.Close()
	var e Enrollment
	err = db.WithDispatchLock(func() error {
		path := filepath.Join(m.StateRoot, "manifest.json")
		current, err := readManifest(path)
		if err != nil {
			return err
		}
		if current.ProjectID != m.ProjectID || !samePath(current.StateRoot, m.StateRoot) {
			return errors.New("enrollment manifest changed project")
		}
		e, err = readEnrollment(current)
		if err != nil {
			return err
		}
		if e.Code != code || e.ProjectID != current.ProjectID || (e.Status != "PENDING" && e.Status != "APPROVED") {
			return errors.New("enrollment code is invalid or already used")
		}
		if e.Role, err = core.NormalizeRole(e.Role); err != nil {
			return err
		}
		if e.Status == "APPROVED" {
			if preserve && (current.StableWorkspaceAnchor == "" || current.CoordinatorSession != e.SessionID) {
				return errors.New("approved enrollment does not match a stable workspace transfer")
			}
			m = current
			return db.RequireEnrolledRole(current.ProjectID, e.SessionID, e.Role)
		}
		if preserve && current.Profile == "disposable" && e.Role == core.RoleCoordinator && current.StableWorkspaceAnchor != "" && current.CoordinatorSession == e.SessionID {
			binding := CoordinatorBinding{Manifest: current, Database: filepath.Join(current.StateRoot, "agent-harness.db")}
			if !binding.HasStableWorkspace() {
				return errors.New("stable transfer projection has no retained workspace")
			}
			if err := db.RequireEnrolledRole(current.ProjectID, e.SessionID, e.Role); err != nil {
				return err
			}
			m, e.Status = current, "APPROVED"
			return writeEnrollment(m, e)
		}
		if time.Now().UTC().After(parseTime(e.ExpiresAt)) {
			return errors.New("enrollment code has expired")
		}
		if preserve {
			prev := current.CoordinatorSession
			binding := CoordinatorBinding{Manifest: current, Database: filepath.Join(current.StateRoot, "agent-harness.db")}
			if current.Profile != "disposable" || e.Role != core.RoleCoordinator || prev == "" || prev == e.SessionID || !nativequeue.ValidThreadID(e.SessionID) || !binding.HasStableWorkspace() {
				return errors.New("stable workspace transfer requires a disposable stable workspace and a newly approved native coordinator")
			}
			if nativequeue.ValidThreadID(prev) {
				unstartedPlanning := current.DispatchMode == "MANUAL" && !current.Autostart && !current.CanaryVerified &&
					!current.TaskCanaryVerified && current.CanaryScheduleID == "" && !current.CanaryNamespacePinned &&
					current.TaskCanaryOutboxID == "" && !current.hasOutstandingMissionWake()
				if err := db.RequireStableCoordinatorTransfer(current.ProjectID, prev, e.SessionID, unstartedPlanning); err != nil {
					return err
				}
				if err := checkNativeStableTransfer(binding, e.SessionID, inspectNative); err != nil {
					return err
				}
			} else if current.DispatchMode != "MANUAL" || current.StableWorkspaceAnchor != "" {
				return errors.New("initial stable workspace transfer requires a disposable manual fixture")
			}
			if current.StableWorkspaceAnchor == "" {
				current.StableWorkspaceAnchor = stableCoordinatorAnchor(prev)
			}
		}
		var replacedCoordinator string
		if e.Role == core.RoleCoordinator {
			if current.CoordinatorSession != e.SessionID && current.hasOutstandingMissionWake() {
				return errors.New("stop the recorded mission wake before replacing its coordinator")
			}
			if current.CoordinatorSession != e.SessionID {
				replacedCoordinator = current.CoordinatorSession
			}
			if replacedCoordinator != "" {
				if !preserve {
					current.StableWorkspaceAnchor = ""
				}
				if current.CanaryNamespacePinned && current.CanaryScheduleID == "" {
					return errors.New("recover the pending activation wake before coordinator replacement")
				}
				if current.CanaryScheduleID != "" && !current.CanaryVerified {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					wake, err := inspectWake(ctx, current, replacedCoordinator, current.CanaryScheduleID)
					cancel()
					if err != nil || wake.ID != current.CanaryScheduleID ||
						!slices.Contains([]string{"failed", "canceled", "expired", "completed_unknown"}, wake.Status) {
						return errors.New("verify the recorded wake canary or confirm its terminal scheduler status before replacing its coordinator")
					}
				}
				if current.TaskCanaryOutboxID != "" {
					status, err := db.HistoricalDirectiveStatus(current.ProjectID, taskCanaryAssignment(current), current.TaskCanaryOutboxID)
					if err != nil || (status["state"] != "DELIVERED" && status["state"] != "RECONCILED_UNKNOWN") {
						return errors.New("reconcile the recorded task canary before replacing its coordinator")
					}
				}
				current.CanaryVerified, current.TaskCanaryVerified = false, false
				current.CanaryScheduleID, current.CanaryEvidence = "", ""
				current.CanaryProjectNamespace = false
				current.CanaryNamespacePinned = false
				current.TaskCanaryTaskID, current.TaskCanaryAssignID, current.TaskCanaryOutboxID = "", "", ""
				current.TaskCanaryQueueID, current.TaskCanaryWakeID = "", ""
				if current.DispatchMode == "ACTIVE" || current.DispatchMode == "CANARY" {
					current.DispatchMode = "PAUSED"
				}
			}
			current.CoordinatorSession = e.SessionID
		}
		if e.Role == core.RoleCoordinator {
			err = db.ApproveProjectCoordinatorWithLockHeld(e.SessionID, current.ProjectID)
		} else {
			err = db.EnrollSessionForProjectRoleWithLockHeld(e.SessionID, current.ProjectID, e.Role)
		}
		if err != nil {
			return err
		}
		if replacedCoordinator != "" {
			current.ApprovedSessions = slices.DeleteFunc(current.ApprovedSessions, func(id string) bool { return id == replacedCoordinator })
		}
		current.ApprovedSessions = appendUnique(current.ApprovedSessions, e.SessionID)
		current.Revision++
		current.UpdatedAt = now()
		if err := writeManifest(path, current); err != nil {
			return err
		}
		m = current
		e.Status = "APPROVED"
		return writeEnrollment(m, e)
	})
	return m, e, err
}

func PreflightReport(m Manifest) Preflight {
	checks := []PreflightCheck{}
	checks = append(checks, pathCheck("project_root", m.ProjectRoot, true))
	checks = append(checks, pathCheck("state_root", m.StateRoot, true))
	checks = append(checks, pathCheck("artifact_root", m.ArtifactRoot, true))
	_, coordinatorErr := discoverCoordinatorSession(m)
	if coordinatorErr != nil {
		checks = append(checks, PreflightCheck{"enrollment", "FAIL", "no registered coordinator session"})
	} else if m.CoordinatorSession != "" && len(m.ApprovedSessions) > 0 {
		checks = append(checks, PreflightCheck{"enrollment", "PASS", "coordinator is explicitly approved"})
	} else {
		checks = append(checks, PreflightCheck{"enrollment", "UNKNOWN", "coordinator is provisionally registered; explicit approval is required for production activation"})
	}
	if rollbackAuthorityValid(m.RollbackOwner) {
		checks = append(checks, PreflightCheck{"rollback_authority", "PASS", "rollback owner and procedure are recorded"})
	} else {
		checks = append(checks, PreflightCheck{"rollback_authority", "FAIL", "rollback owner and procedure are required"})
	}
	nativeStatus, nativeDetail := "UNKNOWN", "native runtime delivery/readback must be observed by the operator"
	if m.NativeDelivery == "PASS" {
		nativeStatus, nativeDetail = "PASS", "observed enrolled project/session hook and MCP evidence"
	}
	schedulerStatus, schedulerDetail := "UNKNOWN", "scheduler capability requires a verified adapter probe"
	if m.Scheduler == "PASS" {
		schedulerStatus, schedulerDetail = "PASS", "read-only scheduler health returned queue capability"
	}
	checks = append(checks, PreflightCheck{"native_delivery", nativeStatus, nativeDetail})
	checks = append(checks, PreflightCheck{"scheduler", schedulerStatus, schedulerDetail})
	ready := true
	for _, c := range checks {
		if c.Status != "PASS" {
			ready = false
		}
	}
	return Preflight{ProjectID: m.ProjectID, Mode: m.DispatchMode, Checks: checks, Ready: ready}
}

func discoverCoordinatorSession(m Manifest) (string, error) {
	if strings.TrimSpace(m.CoordinatorSession) != "" {
		return m.CoordinatorSession, nil
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return "", err
	}
	session, err := db.EnrolledSessionForRole(m.ProjectID, core.RoleCoordinator)
	_ = db.Close()
	return session, err
}

func RecordEvidence(m Manifest) (Manifest, error) {
	if m.CoordinatorSession == "" || len(m.ApprovedSessions) == 0 {
		return m, errors.New("explicitly approved coordinator session is required for production evidence")
	}
	coordinatorSession, err := discoverCoordinatorSession(m)
	if err != nil {
		return m, errors.New("registered coordinator session is required")
	}
	m.CoordinatorSession = coordinatorSession
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	observation, err := db.LatestObservation(m.CoordinatorSession, m.ProjectID)
	_ = db.Close()
	if err != nil {
		return m, fmt.Errorf("native observation evidence unavailable: %w", err)
	}
	if !validNativeObservationEvidence(observation) {
		return m, errors.New("native observation evidence is incomplete")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", approvedSchedulerScript, "health")
	var output boundedOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	err = cmd.Run()
	data := output.Bytes()
	if output.overflow {
		return m, errors.New("scheduler health output exceeded bound")
	}
	if err != nil {
		return m, fmt.Errorf("scheduler health probe failed: %w", err)
	}
	var health struct {
		OK            bool   `json:"ok"`
		TaskScheduler string `json:"taskScheduler"`
		QueueCommand  bool   `json:"queueCommand"`
		CodexPath     string `json:"codexPath"`
	}
	if err := json.Unmarshal(data, &health); err != nil {
		return m, fmt.Errorf("scheduler health returned invalid JSON: %w", err)
	}
	if !health.OK || health.TaskScheduler != "Running" || !health.QueueCommand || health.CodexPath == "" {
		return m, errors.New("scheduler health is not ready for activation")
	}
	m.NativeDelivery = "PASS"
	m.Scheduler = "PASS"
	return persistActivationEdit(m)
}

func validNativeObservationEvidence(observation map[string]any) bool {
	eventName, _ := observation["event_name"].(string)
	coverage, _ := observation["coverage"].(string)
	unsupported, _ := observation["unsupported"].(bool)
	if eventName != "UserPromptSubmit" && eventName != "SessionStart" {
		return false
	}
	return coverage != "" && !unsupported && coverage != "rejected_payload" && coverage != "metadata_truncated"
}

func Activate(m Manifest, mode string, confirm bool) (Manifest, error) {
	if mode != "canary" && mode != "dispatch" {
		return m, errors.New("activation mode must be canary or dispatch")
	}
	if !confirm {
		return m, errors.New("explicit confirmation is required")
	}
	if !rollbackAuthorityValid(m.RollbackOwner) {
		return m, errors.New("activation blocked: rollback authority is not recorded")
	}
	p := PreflightReport(m)
	if !p.Ready {
		return m, errors.New("activation blocked: preflight is not ready")
	}
	if mode == "canary" {
		return m, errors.New("activation blocked: actual native canary result is not recorded")
	}
	if !m.CanaryVerified || !validCanaryEvidence(m, m.CanaryEvidence) {
		return m, errors.New("activation blocked: canary verification is required before dispatch")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	manifestPath := filepath.Join(m.StateRoot, "manifest.json")
	transitionErr := db.SetDispatchModeWithManifest("ACTIVE", func() (func() error, error) {
		if _, err := currentActivationManifest(manifestPath, m); err != nil {
			return nil, err
		}
		previousManifest, err := os.ReadFile(manifestPath)
		if err != nil {
			return nil, err
		}
		m.DispatchMode = "ACTIVE"
		m.Revision++
		m.UpdatedAt = now()
		err = writeManifest(manifestPath, m)
		return func() error { return os.WriteFile(manifestPath, previousManifest, 0600) }, err
	})
	closeErr := db.Close()
	if transitionErr != nil {
		return m, transitionErr
	}
	if closeErr != nil {
		return m, closeErr
	}
	return m, nil
}

func rollbackAuthorityValid(value string) bool {
	parts := strings.SplitN(value, ";procedure=", 2)
	return len(parts) == 2 && strings.TrimSpace(parts[0]) != "" && strings.TrimSpace(parts[1]) != ""
}

func StartCanary(m Manifest, confirm bool) (Manifest, scheduler.Result, error) {
	if !confirm {
		return m, scheduler.Result{}, errors.New("explicit confirmation is required")
	}
	return updateWakeCanary(m, startCanary)
}

func StartProjectCanary(m Manifest, confirm bool) (Manifest, scheduler.Result, error) {
	if !confirm {
		return m, scheduler.Result{}, errors.New("explicit confirmation is required")
	}
	return updateWakeCanary(m, func(current Manifest) (Manifest, scheduler.Result, error) {
		return startCanaryWithNamespace(current, true)
	})
}

func activationCanaryAdapter(m Manifest, session string) (scheduler.Adapter, error) {
	return activationSchedulerAdapter(session, m.ProjectID, m.CanaryProjectNamespace)
}

func activationSchedulerAdapter(session, project string, projectNamespace bool) (scheduler.Adapter, error) {
	if projectNamespace {
		return scheduler.NewProjectAdapter(session, project)
	}
	return scheduler.NewVerifiedAdapter(session), nil
}

// ReconcileCanceledCanary clears an unverified wake only after the scheduler
// confirms its exact registration was canceled. It never starts another wake.
func ReconcileCanceledCanary(m Manifest, confirm bool) (Manifest, scheduler.Result, error) {
	if !confirm {
		return m, scheduler.Result{}, errors.New("explicit confirmation is required")
	}
	return updateWakeCanary(m, func(current Manifest) (Manifest, scheduler.Result, error) {
		adapter, err := activationCanaryAdapter(current, current.CoordinatorSession)
		if err != nil {
			return current, scheduler.Result{}, err
		}
		return reconcileCanceledCanary(current, adapter.InspectWake)
	})
}

func reconcileCanceledCanary(m Manifest, inspect func(context.Context, string) (scheduler.Result, error)) (Manifest, scheduler.Result, error) {
	if (m.DispatchMode != "CANARY" && m.DispatchMode != "PAUSED") || m.CanaryScheduleID == "" || m.CanaryVerified || validCanaryEvidence(m, m.CanaryEvidence) ||
		m.TaskCanaryTaskID != "" || m.TaskCanaryAssignID != "" || m.TaskCanaryOutboxID != "" ||
		m.TaskCanaryQueueID != "" || m.TaskCanaryWakeID != "" || m.TaskCanaryVerified {
		return m, scheduler.Result{}, errors.New("recovery requires an unverified wake with no task canary")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := inspect(ctx, m.CanaryScheduleID)
	if err != nil {
		return m, result, err
	}
	if result.ID != m.CanaryScheduleID || result.Revision < 1 || result.Status != "canceled" || result.DeliveryState != "canceled" {
		return m, result, errors.New("scheduler did not confirm cancellation of the exact activation wake")
	}
	updated := m
	updated.CanaryScheduleID = ""
	updated.CanaryProjectNamespace = false
	updated.CanaryNamespacePinned = false
	updated.CanaryEvidence = ""
	if updated.DispatchMode == "CANARY" {
		updated.DispatchMode = "MANUAL"
	}
	updated.Revision++
	updated.UpdatedAt = now()
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), updated); err != nil {
		return m, result, err
	}
	return updated, result, nil
}

func updateWakeCanary(m Manifest, update func(Manifest) (Manifest, scheduler.Result, error)) (Manifest, scheduler.Result, error) {
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, scheduler.Result{}, err
	}
	defer db.Close()
	var result scheduler.Result
	err = db.WithDispatchLock(func() error {
		current, err := currentActivationManifest(filepath.Join(m.StateRoot, "manifest.json"), m)
		if err != nil {
			return err
		}
		if err := db.RequireEnrolledRole(current.ProjectID, current.CoordinatorSession, core.RoleCoordinator); err != nil {
			return err
		}
		m, result, err = update(current)
		return err
	})
	return m, result, err
}

func startCanary(m Manifest) (Manifest, scheduler.Result, error) {
	return startCanaryWithNamespace(m, false)
}

func startCanaryWithNamespace(m Manifest, projectNamespace bool) (Manifest, scheduler.Result, error) {
	if m.NativeDelivery != "PASS" || m.Scheduler != "PASS" {
		return m, scheduler.Result{}, errors.New("canary blocked: capability evidence is incomplete")
	}
	if m.CoordinatorSession == "" || len(m.ApprovedSessions) == 0 {
		return m, scheduler.Result{}, errors.New("canary blocked: explicitly approved coordinator session is required")
	}
	db, err := store.OpenReadOnly(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, scheduler.Result{}, err
	}
	fenced, err := db.WritableWorkerFenceExists(m.ProjectID)
	_ = db.Close()
	if err != nil {
		return m, scheduler.Result{}, err
	}
	if fenced {
		return m, scheduler.Result{}, errors.New("canary restart is unavailable while the writable checkout fence is present")
	}
	coordinatorSession, err := discoverCoordinatorSession(m)
	if err != nil {
		return m, scheduler.Result{}, errors.New("canary blocked: coordinator session is missing")
	}
	m.CoordinatorSession = coordinatorSession
	if m.CanaryScheduleID != "" && !m.CanaryVerified {
		return m, scheduler.Result{}, errors.New("canary already pending; verify or reconcile the existing registration")
	}
	if m.CanaryNamespacePinned && m.CanaryScheduleID == "" {
		return m, scheduler.Result{}, errors.New("activation wake registration is unconfirmed; reconcile its scheduler effect before retry")
	}
	if m.TaskCanaryOutboxID != "" {
		db, err := store.OpenReadOnly(filepath.Join(m.StateRoot, "agent-harness.db"))
		if err != nil {
			return m, scheduler.Result{}, err
		}
		status, err := db.HistoricalDirectiveStatus(m.ProjectID, taskCanaryAssignment(m), m.TaskCanaryOutboxID)
		_ = db.Close()
		if err != nil || (status["state"] != "DELIVERED" && status["state"] != "RECONCILED_UNKNOWN") {
			return m, scheduler.Result{}, errors.New("reconcile the existing task canary before opening a new wake cycle")
		}
	}
	instance := filepath.Base(m.ProjectRoot)
	nowUTC := time.Now().UTC()
	spec := scheduler.TriggerSpec{Instance: instance, Project: m.ProjectID, Mission: "activation-canary", TriggerID: "activation-canary-" + fmt.Sprint(m.Revision+1), Generation: 1, Thread: m.CoordinatorSession, Earliest: nowUTC.Add(10 * time.Second), Expires: nowUTC.Add(5 * time.Minute)}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	candidate := m
	candidate.CanaryProjectNamespace = projectNamespace
	adapter, err := activationCanaryAdapter(candidate, m.CoordinatorSession)
	if err != nil {
		return m, scheduler.Result{}, err
	}
	if projectNamespace {
		candidate.CanaryNamespacePinned = true
		candidate.CanaryScheduleID, candidate.CanaryEvidence = "", ""
		candidate.CanaryVerified = false
		candidate.DispatchMode = "CANARY"
		candidate.Revision++
		candidate.UpdatedAt = now()
		if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), candidate); err != nil {
			return m, scheduler.Result{}, err
		}
		m = candidate
		spec.TriggerID = "activation-canary-" + fmt.Sprint(m.Revision+1)
	}
	result, err := adapter.EnsureWake(ctx, spec)
	if err != nil {
		return m, result, err
	}
	m.CanaryScheduleID = result.ID
	m.CanaryProjectNamespace = projectNamespace
	m.CanaryVerified = false
	m.CanaryEvidence = ""
	m.TaskCanaryTaskID = ""
	m.TaskCanaryAssignID = ""
	m.TaskCanaryOutboxID = ""
	m.TaskCanaryQueueID = ""
	m.TaskCanaryWakeID = ""
	m.TaskCanaryVerified = false
	m.DispatchMode = "CANARY"
	m.Revision++
	m.UpdatedAt = now()
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
		return m, result, err
	}
	return m, result, nil
}

func StartMissionLoop(m Manifest, missionID string, everyMinutes, durationHours int, confirm bool) (Manifest, scheduler.Result, error) {
	if !confirm {
		return m, scheduler.Result{}, errors.New("explicit confirmation is required")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, scheduler.Result{}, err
	}
	defer db.Close()
	updated := m
	var result scheduler.Result
	err = db.WithDispatchLock(func() error {
		current, err := readManifest(filepath.Join(m.StateRoot, "manifest.json"))
		if err != nil {
			return err
		}
		if current.ProjectID != m.ProjectID || !samePath(current.StateRoot, m.StateRoot) || current.Revision != m.Revision {
			return errors.New("activation manifest changed before mission wake registration")
		}
		adapter, err := activationCanaryAdapter(current, current.CoordinatorSession)
		if err != nil {
			return err
		}
		updated, result, err = startMissionLoop(db, current, missionID, everyMinutes, durationHours, checkDefaultSchedulerRoute, adapter.EnsureWake, adapter.Cancel)
		return err
	})
	return updated, result, err
}

// CheckMissionLoop verifies the current coordinator route without registering a wake.
func CheckMissionLoop(projectRoot, missionID string) error {
	return checkCurrentMissionLoop(projectRoot, missionID, checkDefaultSchedulerRoute)
}

func checkCurrentMissionLoop(projectRoot, missionID string, checkRoute func(context.Context, CoordinatorBinding, store.CoordinatorGrant) error) error {
	binding, err := BindCoordinator(projectRoot)
	if err != nil {
		return err
	}
	db, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	grant, err := checkMissionLoop(db, binding.Manifest, missionID, checkRoute)
	if err != nil {
		return err
	}
	if _, err := currentActivationManifest(filepath.Join(binding.Manifest.StateRoot, "manifest.json"), binding.Manifest); err != nil {
		return err
	}
	return checkMissionLoopEligibility(db, grant)
}

func checkMissionLoopEligibility(db *store.Store, grant store.CoordinatorGrant) error {
	mode, err := db.RuntimeDispatchMode()
	if err != nil {
		return err
	}
	if mode != "ENABLED" {
		return errors.New("mission wake registration requires enabled runtime dispatch")
	}
	mission, err := db.CoordinatorMissionAvailability(grant)
	if err != nil {
		return err
	}
	if !mission.MutationsAvailable || mission.State == core.MissionPaused {
		return errors.New("mission loop requires an initialized open mission")
	}
	return nil
}

func checkMissionLoop(db *store.Store, m Manifest, missionID string, checkRoute func(context.Context, CoordinatorBinding, store.CoordinatorGrant) error) (store.CoordinatorGrant, error) {
	if m.DispatchMode != "ACTIVE" || !m.CanaryVerified || !m.TaskCanaryVerified || m.NativeDelivery != "PASS" || m.Scheduler != "PASS" {
		return store.CoordinatorGrant{}, errors.New("mission loop requires ACTIVE dispatch and verified native/scheduler evidence")
	}
	if !rollbackAuthorityValid(m.RollbackOwner) {
		return store.CoordinatorGrant{}, errors.New("mission loop requires rollback authority")
	}
	if m.hasOutstandingMissionWake() {
		return store.CoordinatorGrant{}, errors.New("mission wake is already recorded; stop it before replacing it")
	}
	coordinatorSession, err := (CoordinatorBinding{Manifest: m}).ApprovedSession()
	if err != nil {
		return store.CoordinatorGrant{}, err
	}
	if m.CanaryScheduleID == "" || m.TaskCanaryWakeID != m.CanaryScheduleID || !validCanaryEvidence(m, m.CanaryEvidence) ||
		m.TaskCanaryOutboxID == "" || m.TaskCanaryQueueID == "" {
		return store.CoordinatorGrant{}, errors.New("mission loop requires both canaries for the current coordinator")
	}
	status, err := db.HistoricalDirectiveStatus(m.ProjectID, taskCanaryAssignment(m), m.TaskCanaryOutboxID)
	if err != nil || status["queued_message_id"] != m.TaskCanaryQueueID {
		return store.CoordinatorGrant{}, errors.New("mission loop task canary does not match the current coordinator and queue receipt")
	}
	grant, err := db.CoordinatorGrant(m.ProjectID)
	if err != nil {
		return store.CoordinatorGrant{}, err
	}
	if !grant.Active || grant.MissionID != missionID || grant.SessionID != coordinatorSession || grant.CodexExecutable == "" {
		return store.CoordinatorGrant{}, errors.New("mission loop requires a current native dispatch grant for this mission and coordinator")
	}
	if err := nativecontrol.ValidateExecutable(grant.CodexExecutable); err != nil {
		return store.CoordinatorGrant{}, err
	}
	if err := checkMissionLoopEligibility(db, grant); err != nil {
		return store.CoordinatorGrant{}, err
	}
	checkCtx, cancelCheck := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCheck()
	binding := CoordinatorBinding{Manifest: m, Database: filepath.Join(m.StateRoot, "agent-harness.db")}
	if err := checkRoute(checkCtx, binding, grant); err != nil {
		return store.CoordinatorGrant{}, err
	}
	return grant, nil
}

func startMissionLoop(db *store.Store, m Manifest, missionID string, everyMinutes, durationHours int,
	checkRoute func(context.Context, CoordinatorBinding, store.CoordinatorGrant) error,
	ensureWake func(context.Context, scheduler.TriggerSpec) (scheduler.Result, error),
	cancelWake func(context.Context, string, int) (scheduler.Result, error),
) (Manifest, scheduler.Result, error) {
	if strings.TrimSpace(missionID) == "" || everyMinutes < 1 || everyMinutes > 1440 || durationHours < 1 || durationHours > 168 {
		return m, scheduler.Result{}, errors.New("mission, interval and bounded duration are invalid")
	}
	grant, err := checkMissionLoop(db, m, missionID, checkRoute)
	if err != nil {
		return m, scheduler.Result{}, err
	}
	nowUTC := time.Now().UTC()
	spec := scheduler.TriggerSpec{Instance: filepath.Base(m.ProjectRoot), Project: m.ProjectID, Mission: missionID, TriggerID: "mission-loop-" + missionID, Generation: m.Revision + 1, Thread: grant.SessionID, Earliest: nowUTC.Add(10 * time.Second), Expires: nowUTC.Add(time.Duration(durationHours) * time.Hour), EveryMinutes: everyMinutes}
	manifestPath := filepath.Join(m.StateRoot, "manifest.json")
	if _, err := currentActivationManifest(manifestPath, m); err != nil {
		return m, scheduler.Result{}, err
	}
	pending := m
	pending.LoopRegistrationPending = true
	pending.LoopProjectNamespace = m.CanaryProjectNamespace
	pending.LoopMissionID = missionID
	pending.LoopEveryMinutes = everyMinutes
	pending.LoopExpiresAt = spec.Expires.Format(time.RFC3339Nano)
	pending.Revision = spec.Generation
	pending.UpdatedAt = now()
	if err := writeManifest(manifestPath, pending); err != nil {
		return m, scheduler.Result{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := ensureWake(ctx, spec)
	if err != nil {
		return pending, result, fmt.Errorf("recurring wake registration is unconfirmed through %s: %w", pending.LoopExpiresAt, err)
	}
	m = pending
	m.LoopRegistrationPending = false
	m.LoopScheduleID = result.ID
	m.LoopScheduleRevision = result.Revision
	m.Revision++
	m.UpdatedAt = now()
	if _, err = currentActivationManifest(manifestPath, pending); err == nil {
		err = writeManifest(manifestPath, m)
	}
	if err != nil {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if _, cleanupErr := cancelWake(cleanupCtx, result.ID, result.Revision); cleanupErr != nil {
			return pending, result, fmt.Errorf("manifest persistence failed and loop cancellation is unresolved through %s: %w (cleanup: %v)", pending.LoopExpiresAt, err, cleanupErr)
		}
		// Clear the intent only after exact cancellation and a matching manifest.
		if _, matchErr := currentActivationManifest(manifestPath, pending); matchErr == nil {
			cleared := clearMissionLoop(pending)
			cleared.Revision++
			cleared.UpdatedAt = now()
			if writeErr := writeManifest(manifestPath, cleared); writeErr == nil {
				return cleared, result, fmt.Errorf("manifest persistence failed; recurring loop was canceled: %w", err)
			}
		}
		return pending, result, fmt.Errorf("recurring loop was canceled; intent still requires reconciliation: %w", err)
	}
	return m, result, nil
}

// The reviewed scheduler invokes bare codex queue. Its coordinator route must
// be observed on the default profile independently of any private worker socket.
func checkDefaultSchedulerRoute(ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant) error {
	socket, err := defaultCodexControlSocket()
	if err != nil {
		return err
	}
	return checkSchedulerCoordinator(ctx, binding, grant, socket)
}

func defaultCodexControlSocket() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return "", errors.New("scheduler default Codex profile could not be established; use manual reconciliation")
	}
	defaultProfile := filepath.Join(home, ".codex")
	if configured := os.Getenv("CODEX_HOME"); configured != "" &&
		(!filepath.IsAbs(configured) || !samePath(configured, defaultProfile)) {
		return "", errors.New("the scheduler route is unverified for this Codex profile override; use manual reconciliation")
	}
	return filepath.Join(defaultProfile, "app-server-control", "app-server-control.sock"), nil
}

func checkNativeStableTransfer(binding CoordinatorBinding, replacement string, inspect func(context.Context, string, string, string) (nativecontrol.Inspection, error)) error {
	socket, err := defaultCodexControlSocket()
	if err != nil {
		return err
	}
	workspace, err := binding.stableWorkspace()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	previous, err := inspect(ctx, socket, workspace, binding.Manifest.CoordinatorSession)
	if err != nil || previous.State != nativecontrol.Mismatch || previous.Reason != "thread_workspace_mismatch" {
		return errors.New("stable transfer requires native observation that the previous coordinator is outside the retained workspace")
	}
	next, err := inspect(ctx, socket, workspace, replacement)
	if err != nil || next.State != nativecontrol.Observed || next.Thread == nil || next.Thread.Ephemeral ||
		(next.Thread.Status != "idle" && next.Thread.Status != "notLoaded") || next.Goal != nil {
		return errors.New("stable transfer requires an observed idle or persisted replacement in the retained workspace")
	}
	return nil
}

func checkSchedulerCoordinator(ctx context.Context, binding CoordinatorBinding, grant store.CoordinatorGrant, socket string) error {
	view, err := nativecontrol.Inspect(ctx, socket, binding.Workspace(grant.Version), grant.SessionID)
	if err != nil {
		return fmt.Errorf("scheduler default Codex route could not verify the delegated workspace: %w", err)
	}
	if view.State != nativecontrol.Observed && view.Reason != "" {
		return fmt.Errorf("scheduler default Codex route could not verify the delegated workspace (%s); use manual reconciliation", view.Reason)
	}
	if !schedulerCoordinatorRouteReady(view, binding.Manifest, grant) {
		return errors.New("scheduler default Codex route could not verify the coordinator in its delegated workspace; use manual reconciliation")
	}
	return nil
}

func schedulerCoordinatorRouteReady(view nativecontrol.Inspection, m Manifest, grant store.CoordinatorGrant) bool {
	if view.State != nativecontrol.Observed || view.Thread == nil || view.Thread.Ephemeral {
		return false
	}
	switch view.Thread.Status {
	case "idle", "active":
		return true
	case "notLoaded":
		// Desktop can own the active writer while the default daemon observes the persisted thread.
		return m.CoordinatorSession == grant.SessionID && m.CanaryVerified && m.TaskCanaryVerified && validCanaryEvidence(m, m.CanaryEvidence)
	default:
		return false
	}
}

func StopMissionLoop(m Manifest, confirm bool) (Manifest, scheduler.Result, error) {
	if !confirm {
		return m, scheduler.Result{}, errors.New("explicit confirmation is required")
	}
	if m.LoopRegistrationPending {
		expires, err := time.Parse(time.RFC3339Nano, m.LoopExpiresAt)
		if err != nil || !time.Now().After(expires) {
			return m, scheduler.Result{}, fmt.Errorf("recurring wake registration is unconfirmed; stop can reconcile it after the recorded lease expires (%s)", m.LoopExpiresAt)
		}
		updated, err := finalizeMissionLoopStop(m)
		if err != nil {
			return updated, scheduler.Result{}, err
		}
		if updated.hasOutstandingMissionWake() {
			return updated, scheduler.Result{}, errors.New("mission wake changed before lease reconciliation")
		}
		return updated, scheduler.Result{Status: "registration_lease_expired"}, nil
	}
	if m.LoopScheduleID == "" || m.LoopScheduleRevision < 1 {
		return m, scheduler.Result{}, errors.New("mission loop is not registered")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adapter, err := activationSchedulerAdapter(m.CoordinatorSession, m.ProjectID, m.LoopProjectNamespace)
	if err != nil {
		return m, scheduler.Result{}, err
	}
	result, err := adapter.InspectWake(ctx, m.LoopScheduleID)
	if err != nil {
		return m, result, err
	}
	if result.Revision != m.LoopScheduleRevision {
		return m, result, errors.New("stale mission loop scheduler revision")
	}
	if result.Thread != m.CoordinatorSession {
		return m, result, errors.New("mission loop scheduler record does not match the enrolled coordinator")
	}
	if result.Status != "completed_unknown" && result.Status != "canceled" && result.Status != "failed" && result.Status != "expired" {
		result, err = adapter.Cancel(ctx, m.LoopScheduleID, m.LoopScheduleRevision)
		if err != nil {
			return m, result, err
		}
	}
	updated, err := finalizeMissionLoopStop(m)
	return updated, result, err
}

func finalizeMissionLoopStop(m Manifest) (Manifest, error) {
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	defer db.Close()
	updated := m
	err = db.WithDispatchLock(func() error {
		path := filepath.Join(m.StateRoot, "manifest.json")
		current, err := readManifest(path)
		if err != nil {
			return err
		}
		if current.ProjectID != m.ProjectID || !samePath(current.StateRoot, m.StateRoot) {
			return errors.New("activation manifest changed project before wake reconciliation")
		}
		updated = current
		if current.LoopScheduleID != m.LoopScheduleID || current.LoopScheduleRevision != m.LoopScheduleRevision ||
			current.LoopMissionID != m.LoopMissionID || current.LoopProjectNamespace != m.LoopProjectNamespace ||
			current.LoopRegistrationPending != m.LoopRegistrationPending || current.LoopExpiresAt != m.LoopExpiresAt ||
			current.CoordinatorSession != m.CoordinatorSession {
			return nil
		}
		updated = clearMissionLoop(current)
		updated.Revision++
		updated.UpdatedAt = now()
		return writeManifest(path, updated)
	})
	return updated, err
}

func (m Manifest) hasOutstandingMissionWake() bool {
	return m.LoopRegistrationPending || m.LoopScheduleID != ""
}

func clearMissionLoop(m Manifest) Manifest {
	m.LoopRegistrationPending = false
	m.LoopScheduleID = ""
	m.LoopScheduleRevision = 0
	m.LoopProjectNamespace = false
	m.LoopMissionID = ""
	m.LoopEveryMinutes = 0
	m.LoopExpiresAt = ""
	return m
}

func VerifyCanary(m Manifest, evidence string, confirm bool) (Manifest, scheduler.Result, error) {
	if !confirm {
		return m, scheduler.Result{}, errors.New("explicit confirmation is required")
	}
	return updateWakeCanary(m, func(current Manifest) (Manifest, scheduler.Result, error) {
		return verifyCanary(current, evidence)
	})
}

func verifyCanary(m Manifest, evidence string) (Manifest, scheduler.Result, error) {
	if m.CanaryScheduleID == "" {
		return m, scheduler.Result{}, errors.New("no canary registration is pending")
	}
	if strings.TrimSpace(evidence) == "" {
		return m, scheduler.Result{}, errors.New("observed native canary evidence reference is required")
	}
	if !validCanaryEvidence(m, evidence) {
		return m, scheduler.Result{}, errors.New("canary evidence must include the exact coordinator session, success marker, and schedule ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adapter, err := activationCanaryAdapter(m, m.CoordinatorSession)
	if err != nil {
		return m, scheduler.Result{}, err
	}
	result, err := adapter.InspectWake(ctx, m.CanaryScheduleID)
	if err != nil {
		return m, result, err
	}
	if m.CanaryProjectNamespace && !matchesProjectCanaryReceipt(m, result) {
		return m, result, errors.New("project activation wake has no exact terminal queue receipt for the enrolled coordinator")
	}
	if result.Status == "failed" || result.Status == "canceled" || result.DeliveryState == "transport_failed" {
		return m, result, errors.New("canary registration did not reach a usable terminal state")
	}
	m.CanaryVerified = true
	m.CanaryEvidence = evidence
	m.Revision++
	m.UpdatedAt = now()
	if err := writeManifest(filepath.Join(m.StateRoot, "manifest.json"), m); err != nil {
		return m, result, err
	}
	return m, result, nil
}

func matchesProjectCanaryReceipt(m Manifest, result scheduler.Result) bool {
	return result.ID == m.CanaryScheduleID && result.Thread == m.CoordinatorSession && nativequeue.ValidThreadID(result.QueuedMessageID) &&
		result.Status == "completed_unknown" && result.DeliveryState == "turn_start_unknown"
}

func StartTaskCanary(m Manifest, codexPath string, confirm bool) (Manifest, nativequeue.Result, error) {
	return startTaskCanary(m, codexPath, confirm, true, nativequeue.Queue)
}

func startTaskCanary(m Manifest, codexPath string, confirm, requireNativeID bool, queue func(context.Context, string, string, string) (nativequeue.Result, error)) (Manifest, nativequeue.Result, error) {
	if !confirm {
		return m, nativequeue.Result{}, errors.New("explicit confirmation is required")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, nativequeue.Result{}, err
	}
	defer db.Close()
	var queued nativequeue.Result
	err = db.WithDispatchLock(func() error {
		path := filepath.Join(m.StateRoot, "manifest.json")
		current, err := readManifest(path)
		if err != nil {
			return err
		}
		if current.ProjectID != m.ProjectID || !samePath(current.StateRoot, m.StateRoot) ||
			current.CanaryScheduleID != m.CanaryScheduleID || current.CoordinatorSession != m.CoordinatorSession {
			return errors.New("canary activation binding changed")
		}
		m = current
		if !m.CanaryVerified || m.DispatchMode != "CANARY" || m.CanaryScheduleID == "" || m.CoordinatorSession == "" {
			return errors.New("task canary requires a verified native-wake canary and an enrolled coordinator")
		}
		coordinator, err := dispatchCoordinator(db, m)
		if err != nil {
			return err
		}
		if requireNativeID && !nativequeue.ValidThreadID(coordinator) {
			return errors.New("task canary requires the coordinator's native thread UUID")
		}
		if m.TaskCanaryOutboxID != "" {
			if m.TaskCanaryWakeID != m.CanaryScheduleID {
				return errors.New("previous task canary is not bound to the current wake cycle")
			}
			queued.QueuedID = m.TaskCanaryQueueID
			if queued.QueuedID != "" {
				return nil
			}
			receipt, err := db.HistoricalDirectiveStatus(m.ProjectID, taskCanaryAssignment(m), m.TaskCanaryOutboxID)
			if err != nil || receipt["queued_message_id"] == "" {
				return errors.New("existing task canary requires delivery reconciliation")
			}
			queued.QueuedID = receipt["queued_message_id"]
			m.TaskCanaryQueueID = queued.QueuedID
			return writeManifest(path, m)
		}
		reservation, err := db.ReserveTaskCanary(m.ProjectID, coordinator, m.CanaryScheduleID)
		if err != nil {
			return err
		}
		m.TaskCanaryTaskID = reservation.TaskID
		m.TaskCanaryAssignID = reservation.AssignmentID
		m.TaskCanaryOutboxID = reservation.OutboxID
		m.TaskCanaryWakeID = m.CanaryScheduleID
		m.TaskCanaryVerified = false
		m.Revision++
		m.UpdatedAt = now()
		if err := writeManifest(path, m); err != nil {
			return err
		}
		if !reservation.Fresh {
			return errors.New("task canary reservation recovered; reconcile its existing effect")
		}
		directive := fmt.Sprintf("AGENT-HARNESS v1;kind=TASK_DIRECTIVE;project=%s;mission=%s;task=%s;assignment=%s;generation=%d;session=%s;outbox=%s;objective=read-only task canary;next=perform one bounded read-only reconciliation and reply AGENT_HARNESS_TASK_CANARY_OK;do not modify files or dispatch work",
			m.ProjectID, reservation.MissionID, reservation.TaskID, reservation.AssignmentID, reservation.Generation, coordinator, reservation.OutboxID)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		queued, err = queue(ctx, codexPath, coordinator, directive)
		if err != nil {
			return errors.Join(err, db.SetOutboxState(reservation.OutboxID, "UNKNOWN"))
		}
		if err := db.SetOutboxSubmittedUnknown(reservation.OutboxID, queued.QueuedID); err != nil {
			return err
		}
		m.TaskCanaryQueueID = queued.QueuedID
		return writeManifest(path, m)
	})
	return m, queued, err
}

func VerifyTaskCanary(m Manifest, evidence string, confirm bool) (Manifest, error) {
	if !confirm {
		return m, errors.New("explicit confirmation is required")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	defer db.Close()
	err = db.WithDispatchLock(func() error {
		path := filepath.Join(m.StateRoot, "manifest.json")
		current, err := readManifest(path)
		if err != nil {
			return err
		}
		if current.ProjectID != m.ProjectID || !samePath(current.StateRoot, m.StateRoot) ||
			current.CanaryScheduleID != m.CanaryScheduleID || current.TaskCanaryOutboxID != m.TaskCanaryOutboxID {
			return errors.New("task canary binding changed")
		}
		m = current
		if m.TaskCanaryOutboxID == "" || m.TaskCanaryQueueID == "" {
			return errors.New("no task canary delivery is pending")
		}
		if m.TaskCanaryWakeID != "" && m.TaskCanaryWakeID != m.CanaryScheduleID {
			return errors.New("task canary belongs to a different wake cycle")
		}
		if !validTaskCanaryEvidence(m, evidence) {
			return errors.New("task canary evidence must include the exact coordinator session, success marker, and queued message ID")
		}
		status, err := db.HistoricalDirectiveStatus(m.ProjectID, taskCanaryAssignment(m), m.TaskCanaryOutboxID)
		if err != nil || status["queued_message_id"] != m.TaskCanaryQueueID {
			return errors.New("task canary queue readback could not be verified")
		}
		if m.TaskCanaryWakeID != "" {
			if err := db.CompleteVerifiedTaskCanary(m.ProjectID, m.CoordinatorSession, m.TaskCanaryWakeID, m.TaskCanaryTaskID,
				m.TaskCanaryAssignID, m.TaskCanaryOutboxID, m.TaskCanaryQueueID, evidence); err != nil {
				return err
			}
		}
		if m.TaskCanaryVerified {
			return nil
		}
		m.TaskCanaryVerified = true
		m.Revision++
		m.UpdatedAt = now()
		return writeManifest(path, m)
	})
	return m, err
}

func taskCanaryAssignment(m Manifest) core.Assignment {
	return core.Assignment{ID: m.TaskCanaryAssignID, TaskID: m.TaskCanaryTaskID, SessionID: m.CoordinatorSession, Generation: 1}
}

func Reconcile(m Manifest, codexPath string, limit int, confirm bool) (map[string]any, error) {
	return reconcileWithQueueForMissionTask(m, "", "", 0, 0, codexPath, limit, confirm, true, nil, nativequeue.Queue, nil, "", "", nil)
}

func reconcileWithQueue(m Manifest, codexPath string, limit int, confirm bool, queue func(context.Context, string, string, string) (nativequeue.Result, error)) (map[string]any, error) {
	return reconcileWithQueueForMissionTask(m, "", "", 0, 0, codexPath, limit, confirm, false, nil, queue, nil, "", "", nil)
}

func reconcileWithQueueForMissionTask(m Manifest, missionID, selectedTaskID string, selectedVersion, dispatchEpoch int, codexPath string, limit int, confirm, requireNativeID bool, grant *store.CoordinatorGrant, queue func(context.Context, string, string, string) (nativequeue.Result, error), continuationDB *store.Store, continuationRequest, selectedSession string, verifySnapshot func(store.Workspace) error) (map[string]any, error) {
	if !confirm {
		return nil, errors.New("explicit confirmation is required")
	}
	if m.DispatchMode != "ACTIVE" {
		return nil, errors.New("reconcile requires ACTIVE dispatch mode")
	}
	if !rollbackAuthorityValid(m.RollbackOwner) {
		return nil, errors.New("reconcile blocked: rollback authority is not recorded")
	}
	if limit < 1 || limit > 10 {
		return nil, errors.New("limit must be between 1 and 10")
	}
	if strings.TrimSpace(codexPath) == "" {
		return nil, errors.New("codex path is required")
	}
	db := continuationDB
	if db == nil {
		var err error
		db, err = store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
		if err != nil {
			return nil, err
		}
		defer db.Close()
	}
	withDispatchLock := db.WithDispatchLock
	if continuationDB != nil {
		// The continuation holds the fence through durable finalization.
		withDispatchLock = func(fn func() error) error { return fn() }
	}
	coordinatorSession, err := dispatchCoordinator(db, m)
	if err != nil {
		return nil, err
	}
	var tasks []core.Task
	if grant == nil {
		tasks, err = db.ReadyNativeTasks(m.ProjectID, missionID, selectedTaskID, coordinatorSession, limit)
	} else {
		tasks, err = db.ReadyDelegatedNativeTasks(*grant, selectedTaskID, limit)
	}
	if err != nil {
		return nil, err
	}
	results := []map[string]any{}
	if selectedTaskID != "" && len(tasks) == 0 {
		status, err := db.StatusForProject(selectedTaskID, m.ProjectID)
		if err != nil {
			return nil, err
		}
		// A claim may have persisted before a crash or a lost finalization.
		// Leave its delivery unresolved until the exact directive is reconciled.
		if status["state"] == core.Ready && status["version"] == selectedVersion {
			if err := db.CheckMissionDispatchEpoch(m.ProjectID, missionID, dispatchEpoch); err != nil {
				results = append(results, map[string]any{"task_id": selectedTaskID, "state": "SKIPPED", "error": err.Error()})
			} else if continuationDB != nil && continuationRequest != "" {
				reason, err := db.SelectedTaskDispatchHold(m.ProjectID, missionID, selectedTaskID, selectedVersion)
				if err != nil {
					return nil, err
				}
				if reason != "" {
					results = append(results, map[string]any{"task_id": selectedTaskID, "state": "SKIPPED", "reason": reason})
				}
			}
		}
	}
	for _, task := range tasks {
		if selectedTaskID != "" && task.Version != selectedVersion {
			return nil, errors.New("continuation task changed after selection; reconcile its prior dispatch before retrying")
		}
		targetSession := coordinatorSession
		var pool []string
		if task.RequiredRole != "" && task.RequiredRole != core.RoleCoordinator {
			if grant != nil && grant.NativeSocket != "" {
				pool, err = db.UnassignedBoundNativeWorkersForTask(*grant, task.RequiredRole, task.ID)
				if err == nil && selectedSession != "" {
					if slices.Contains(pool, selectedSession) {
						pool = []string{selectedSession}
					} else {
						pool = nil
					}
				}
			} else {
				targetSession, err = db.UnassignedNativeDispatchSessionForRole(m.ProjectID, task.RequiredRole)
			}
			if err != nil {
				results = append(results, map[string]any{"task_id": task.ID, "required_role": task.RequiredRole, "state": "SKIPPED", "error": err.Error()})
				continue
			}
		}
		if requireNativeID && len(pool) == 0 && !nativequeue.ValidThreadID(targetSession) {
			results = append(results, map[string]any{"task_id": task.ID, "state": "UNAVAILABLE", "error": "target is not enrolled with a native thread UUID"})
			continue
		}
		requestID := "reconcile/" + fmt.Sprint(m.Revision) + "/" + task.ID + "/" + fmt.Sprint(task.Version)
		var result map[string]any
		stopAfter := false
		if err := withDispatchLock(func() error {
			if selectedTaskID != "" {
				if err := db.CheckMissionDispatchEpoch(m.ProjectID, missionID, dispatchEpoch); err != nil {
					result = map[string]any{"task_id": selectedTaskID, "state": "SKIPPED", "error": err.Error()}
					return nil
				}
			}
			if err := db.RequireEnrolledRole(m.ProjectID, coordinatorSession, core.RoleCoordinator); err != nil {
				return err
			}
			if grant != nil && grant.NativeSocket != "" {
				if err := db.ValidateCoordinatorGrant(*grant); err != nil {
					return err
				}
				inspect := func(ctx context.Context, _, _, thread string) (nativecontrol.Inspection, error) {
					return inspectDelegatedDispatchTarget(ctx, db, m, *grant, thread, verifySnapshot)
				}
				checked, err := selectNativeDispatchTarget(grant.NativeSocket, m.ProjectRoot, pool, inspect)
				if err != nil {
					return err
				}
				if checked.SessionID == "" {
					result = map[string]any{"task_id": task.ID, "state": "WAIT", "reason": checked.Reason, "native_observation": checked.Observation}
					return nil
				}
				targetSession = checked.SessionID
			}
			var assignment core.Assignment
			var outboxID, objective string
			var claimErr error
			if continuationRequest != "" {
				assignment, outboxID, objective, claimErr = db.ClaimAndQueueMissionDispatch(m.ProjectID, task.ID, targetSession, task.Version, requestID, grant,
					store.MissionDispatch{MissionID: missionID, RequestID: continuationRequest, Coordinator: coordinatorSession})
			} else if grant == nil {
				assignment, outboxID, objective, claimErr = db.ClaimAndQueueTaskDirective(task.ID, targetSession, m.ProjectID, task.Version, requestID)
			} else {
				assignment, outboxID, objective, claimErr = db.ClaimAndQueueDelegatedTaskDirective(*grant, task.ID, targetSession, task.Version, requestID)
			}
			if claimErr != nil {
				result = map[string]any{"task_id": task.ID, "state": "SKIPPED", "error": claimErr.Error()}
				return nil
			}
			var err error
			result, err = submitTaskDirective(db, m.ProjectID, assignment, outboxID, objective, codexPath, queue)
			if err != nil {
				return err
			}
			result["required_role"] = task.RequiredRole
			stopAfter = result["state"] != "SUBMITTED_UNKNOWN"
			return nil
		}); err != nil {
			return nil, err
		}
		results = append(results, result)
		if stopAfter {
			break
		}
	}
	return map[string]any{"project_id": m.ProjectID, "mission_id": missionID, "mode": m.DispatchMode, "limit": limit, "considered": len(tasks), "results": results}, nil
}

func taskDirectiveHeader(projectID string, assignment core.Assignment, outboxID string) string {
	return fmt.Sprintf("AGENT-HARNESS v1;kind=TASK_DIRECTIVE;project=%s;task=%s;assignment=%s;generation=%d;session=%s;outbox=%s", projectID, assignment.TaskID, assignment.ID, assignment.Generation, assignment.SessionID, outboxID)
}

func taskDirective(projectID string, assignment core.Assignment, outboxID, objective string) string {
	safeObjective := strings.NewReplacer(";", " ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(objective))
	if len(safeObjective) > 500 {
		end := 500
		for !utf8.RuneStart(safeObjective[end]) {
			end--
		}
		safeObjective = safeObjective[:end]
	}
	return fmt.Sprintf("%s;objective=%s;next=read the matching queue receipt and task_context with task_delivery_status. Use its pinned objective, artifact policy and prerequisite references. Apply any agent definition only within this task and your authorized policies. Report evidence using required_gate. If task_context_status is UNAVAILABLE, preserve the receipt and report the missing context without guessing. If awaiting acknowledgement and task_complete_native_handoff is available, perform the bounded work and use that tool to record the receipt, checkpoint and claim together. Otherwise acknowledge with task_delivery_ack if needed and use task_checkpoint and evidence_submit after work. Do not dispatch additional work", taskDirectiveHeader(projectID, assignment, outboxID), safeObjective)
}

func submitTaskDirective(db *store.Store, projectID string, assignment core.Assignment, outboxID, objective, codexPath string,
	queue func(context.Context, string, string, string) (nativequeue.Result, error),
) (map[string]any, error) {
	directive := taskDirective(projectID, assignment, outboxID, objective)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	queued, queueErr := queue(ctx, codexPath, assignment.SessionID, directive)
	result := map[string]any{"task_id": assignment.TaskID, "assignment_id": assignment.ID, "outbox_id": outboxID, "session_id": assignment.SessionID}
	if queueErr != nil {
		state := "UNKNOWN"
		var err error
		if nativequeue.NotStarted(queueErr) {
			state = "FAILED_DEFINITE"
			err = db.RecordDefiniteDirectiveFailure(projectID, assignment, outboxID, queueErr)
		} else {
			err = db.SetOutboxState(outboxID, state)
		}
		if err != nil {
			return nil, fmt.Errorf("queue outcome and outbox state are unresolved: %w", err)
		}
		result["state"], result["error"] = state, queueErr.Error()
		return result, nil
	}
	if err := db.SetOutboxSubmittedUnknown(outboxID, queued.QueuedID); err != nil {
		return nil, fmt.Errorf("queue succeeded but outbox state is unresolved: %w", err)
	}
	result["state"], result["queued_message_id"] = "SUBMITTED_UNKNOWN", queued.QueuedID
	return result, nil
}

func dispatchCoordinator(db *store.Store, m Manifest) (string, error) {
	if strings.TrimSpace(m.CoordinatorSession) == "" {
		return db.NativeDispatchSessionForRole(m.ProjectID, core.RoleCoordinator)
	}
	if err := db.RequireEnrolledRole(m.ProjectID, m.CoordinatorSession, core.RoleCoordinator); err != nil {
		return "", fmt.Errorf("native dispatch requires an enrolled coordinator: %w", err)
	}
	return m.CoordinatorSession, nil
}

// ContinueMission performs one durable mission decision and, only when the
// decision selects a READY successor, performs one bounded native dispatch.
// Unknown delivery is returned to the operator; it is never retried here.
func ContinueMission(m Manifest, missionID, requestID, codexPath string, confirm bool) (map[string]any, error) {
	return continueMission(m, missionID, requestID, codexPath, confirm, nil, nativequeue.Queue, false, nil)
}

func ContinueDelegatedMission(m Manifest, grant store.CoordinatorGrant, requestID string) (map[string]any, error) {
	return ContinueDelegatedMissionWithSnapshotVerifier(m, grant, requestID, nil)
}

func ContinueDelegatedMissionWithSnapshotVerifier(m Manifest, grant store.CoordinatorGrant, requestID string, verifySnapshot func(store.Workspace) error) (map[string]any, error) {
	queue := nativequeue.Queue
	if grant.NativeSocket != "" {
		queue = func(ctx context.Context, codexPath, thread, message string) (nativequeue.Result, error) {
			return nativequeue.QueueAtSocket(ctx, codexPath, thread, message, grant.NativeSocket)
		}
	}
	return continueDelegatedMissionWithSlot(m, grant, requestID, queue, false, verifySnapshot)
}

func continueDelegatedMission(m Manifest, grant store.CoordinatorGrant, requestID string, queue func(context.Context, string, string, string) (nativequeue.Result, error)) (map[string]any, error) {
	return continueDelegatedMissionWithSlot(m, grant, requestID, queue, false, nil)
}

func continueDelegatedMissionWithSlot(m Manifest, grant store.CoordinatorGrant, requestID string, queue func(context.Context, string, string, string) (nativequeue.Result, error), batchSlot bool, verifySnapshot func(store.Workspace) error) (map[string]any, error) {
	if m.ProjectID != grant.ProjectID || m.CoordinatorSession != grant.SessionID ||
		!m.CanaryVerified || !m.TaskCanaryVerified || m.NativeDelivery != "PASS" || m.Scheduler != "PASS" {
		return nil, errors.New("delegated dispatch requires the bound coordinator and verified native activation")
	}
	return continueMission(m, grant.MissionID, requestID, grant.CodexExecutable, true, &grant, queue, batchSlot, verifySnapshot)
}

func continueMission(m Manifest, missionID, requestID, codexPath string, confirm bool, grant *store.CoordinatorGrant, queue func(context.Context, string, string, string) (nativequeue.Result, error), batchSlot bool, verifySnapshot func(store.Workspace) error) (map[string]any, error) {
	if !confirm {
		return nil, errors.New("explicit confirmation is required")
	}
	if m.DispatchMode != "ACTIVE" {
		return nil, errors.New("mission continuation requires ACTIVE dispatch mode")
	}
	if !rollbackAuthorityValid(m.RollbackOwner) {
		return nil, errors.New("mission continuation blocked: rollback authority is not recorded")
	}
	if strings.TrimSpace(missionID) == "" || strings.TrimSpace(requestID) == "" {
		return nil, errors.New("mission and request IDs are required")
	}
	if strings.TrimSpace(codexPath) == "" {
		return nil, errors.New("codex path is required")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var result map[string]any
	err = db.WithDispatchLock(func() error {
		if batchSlot {
			current, err := BindCoordinator(m.ProjectRoot)
			if err != nil || grant == nil || current.Manifest.ProjectID != m.ProjectID ||
				filepath.Clean(current.Manifest.StateRoot) != filepath.Clean(m.StateRoot) ||
				current.Manifest.DispatchMode != "ACTIVE" || !current.Manifest.CanaryVerified || !current.Manifest.TaskCanaryVerified ||
				current.Manifest.NativeDelivery != "PASS" || current.Manifest.Scheduler != "PASS" || !rollbackAuthorityValid(current.Manifest.RollbackOwner) {
				return errors.New("capacity dispatch requires the current verified native activation")
			}
			if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
				return errors.New("capacity dispatch requires the current coordinator enrollment")
			}
			m = current.Manifest
		}
		owned, err := db.OwnsDispatchBatchSlot(m.ProjectID, missionID, requestID)
		if err != nil {
			return err
		}
		if owned != batchSlot {
			return errors.New("capacity slot IDs are reserved to the owning batch")
		}
		result, err = continueMissionLocked(db, m, missionID, requestID, codexPath, grant, queue, verifySnapshot)
		return err
	})
	return result, err
}

func continueMissionLocked(db *store.Store, m Manifest, missionID, requestID, codexPath string, grant *store.CoordinatorGrant, queue func(context.Context, string, string, string) (nativequeue.Result, error), verifySnapshot func(store.Workspace) error) (map[string]any, error) {
	coordinatorSession, err := dispatchCoordinator(db, m)
	if err != nil {
		return nil, err
	}
	var decision map[string]any
	if grant == nil {
		decision, err = db.ContinueNativeMission(m.ProjectID, missionID, requestID, coordinatorSession)
	} else if grant.NativeSocket != "" {
		decision, err = continueWithNativeRoutes(db, m, *grant, requestID, verifySnapshot)
	} else {
		decision, err = db.ContinueDelegatedNativeMission(*grant, requestID)
	}
	if err != nil {
		return nil, err
	}
	if decision["action"] != "DISPATCH" {
		return map[string]any{"ok": true, "operation": "mission_continue", "decision": decision}, nil
	}
	if existing, ok := decision["dispatch"].(map[string]any); ok && existing != nil {
		return map[string]any{"ok": true, "operation": "mission_continue", "decision": decision}, nil
	}
	scope := store.MissionDispatch{MissionID: missionID, RequestID: requestID, Coordinator: coordinatorSession}
	recovered, err := db.RecoverMissionDispatch(m.ProjectID, scope)
	if err != nil {
		return nil, err
	}
	if recovered != nil {
		dispatch := map[string]any{"project_id": m.ProjectID, "mission_id": missionID, "mode": m.DispatchMode, "limit": 1, "considered": 1, "results": []map[string]any{recovered}}
		result, err := db.FinalizeMissionContinuation(m.ProjectID, missionID, requestID, dispatch)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "operation": "mission_continue", "decision": result}, nil
	}
	taskID, _ := decision["task_id"].(string)
	taskVersion, err := strconv.Atoi(fmt.Sprint(decision["task_version"]))
	if err != nil || taskVersion < 1 || taskID == "" {
		return nil, errors.New("continuation has no valid selected task version")
	}
	dispatchEpoch := 0 // Existing decisions precede the first mission dispatch fence.
	if value, ok := decision["dispatch_epoch"]; ok {
		dispatchEpoch, err = strconv.Atoi(fmt.Sprint(value))
		if err != nil || dispatchEpoch < 0 {
			return nil, errors.New("continuation has no valid dispatch fence")
		}
	}
	target, _ := decision["target_session"].(string)
	dispatch, err := reconcileWithQueueForMissionTask(m, missionID, taskID, taskVersion, dispatchEpoch, codexPath, 1, true, true, grant, queue, db, requestID, target, verifySnapshot)
	if err != nil {
		return nil, err
	}
	if results, ok := dispatch["results"].([]map[string]any); !ok || len(results) == 0 {
		return nil, errors.New("continuation dispatch produced no task outcome; manual reconciliation is required")
	}
	result, err := db.FinalizeMissionContinuation(m.ProjectID, missionID, requestID, dispatch)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "operation": "mission_continue", "decision": result}, nil
}

func validTaskCanaryEvidence(m Manifest, evidence string) bool {
	fields := map[string]string{}
	for _, part := range strings.Split(evidence, ";") {
		key, value, ok := strings.Cut(part, ":")
		if !ok {
			key, value, ok = strings.Cut(part, "=")
		}
		if ok {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return fields["native-session"] == m.CoordinatorSession && fields["marker"] == "AGENT_HARNESS_TASK_CANARY_OK" && fields["queued"] == m.TaskCanaryQueueID
}

func validCanaryEvidence(m Manifest, evidence string) bool {
	fields := map[string]string{}
	for _, part := range strings.Split(evidence, ";") {
		key, value, ok := strings.Cut(part, ":")
		if !ok {
			key, value, ok = strings.Cut(part, "=")
		}
		if ok {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return fields["native-session"] == m.CoordinatorSession && fields["marker"] == "AGENT_HARNESS_CANARY_OK" && fields["schedule"] == m.CanaryScheduleID
}

func Pause(m Manifest) (Manifest, error) {
	return pauseWithLoopStop(m, StopMissionLoop)
}

func pauseWithLoopStop(m Manifest, stop func(Manifest, bool) (Manifest, scheduler.Result, error)) (Manifest, error) {
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	manifestPath := filepath.Join(m.StateRoot, "manifest.json")
	var paused Manifest
	transitionErr := db.SetDispatchModeWithManifest("PAUSED", func() (func() error, error) {
		current, err := readManifest(manifestPath)
		if err != nil {
			return nil, err
		}
		if current.ProjectID != m.ProjectID || !samePath(current.StateRoot, m.StateRoot) {
			return nil, errors.New("activation manifest changed project during pause")
		}
		paused = current
		if current.DispatchMode == "PAUSED" {
			return nil, nil
		}
		previousManifest, err := os.ReadFile(manifestPath)
		if err != nil {
			return nil, err
		}
		paused.DispatchMode = "PAUSED"
		paused.Revision++
		paused.UpdatedAt = now()
		return func() error { return os.WriteFile(manifestPath, previousManifest, 0600) }, writeManifest(manifestPath, paused)
	})
	closeErr := db.Close()
	if transitionErr != nil {
		return m, transitionErr
	}
	if closeErr != nil {
		return paused, closeErr
	}
	if !paused.hasOutstandingMissionWake() {
		return paused, nil
	}
	updated, _, err := stop(paused, true)
	if err != nil {
		return paused, fmt.Errorf("dispatch paused; reconcile the outstanding mission wake: %w", err)
	}
	return updated, nil
}

func pathCheck(name, path string, required bool) PreflightCheck {
	if path == "" {
		return PreflightCheck{name, "FAIL", "path is empty"}
	}
	info, err := os.Stat(path)
	if err != nil {
		status := "FAIL"
		if !required {
			status = "UNKNOWN"
		}
		return PreflightCheck{name, status, err.Error()}
	}
	if !info.IsDir() {
		return PreflightCheck{name, "FAIL", "path is not a directory"}
	}
	return PreflightCheck{name, "PASS", path}
}

func canonicalRoot(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("project root is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("project root is not a directory")
	}
	return filepath.Clean(abs), nil
}

func readManifest(path string) (Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, err
	}
	if m.SchemaVersion != manifestVersion || m.ProjectID == "" || m.ProjectRoot == "" || m.StateRoot == "" || m.ArtifactRoot == "" {
		return Manifest{}, errors.New("invalid activation manifest")
	}
	return m, nil
}

func writeManifest(path string, m Manifest) error { return writeJSON(path, m) }

func readEnrollment(m Manifest) (Enrollment, error) {
	b, err := os.ReadFile(filepath.Join(m.StateRoot, "enrollment.json"))
	if err != nil {
		return Enrollment{}, err
	}
	var e Enrollment
	err = json.Unmarshal(b, &e)
	return e, err
}

func writeEnrollment(m Manifest, e Enrollment) error {
	return writeJSON(filepath.Join(m.StateRoot, "enrollment.json"), e)
}

func writeJSON(path string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func samePath(a, b string) bool        { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
func now() string                      { return time.Now().UTC().Format(time.RFC3339Nano) }
func parseTime(value string) time.Time { t, _ := time.Parse(time.RFC3339Nano, value); return t }
func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
func randomCode() string {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		digest := sha256.Sum256([]byte(now()))
		return hex.EncodeToString(digest[:])[:12]
	}
	return hex.EncodeToString(b)
}
func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex.EncodeToString(b[0:4]), hex.EncodeToString(b[4:6]), hex.EncodeToString(b[6:8]), hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:16]))
}
