package activation

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// CoordinatorBinding derives the database from its installed directory. A
// manifest can describe an enrollment but cannot redirect this connection.
type CoordinatorBinding struct {
	Manifest Manifest
	Database string
}

// SchedulerObservation reports recorded setup and registration state. Pending
// execution and scheduler reachability require a separate native observation.
type SchedulerObservation struct {
	RecordedCheck          string `json:"recorded_check"`
	Registration           string `json:"registration"`
	AutonomousContinuation string `json:"autonomous_continuation"`
	WakeExpiresAt          string `json:"wake_expires_at,omitempty"`
}

// ObservedProjectRuntime reads the activation mode and scheduler record from
// one bound manifest. The SQLite dispatch fence is a separate observation.
func ObservedProjectRuntime(database, projectID string) (string, SchedulerObservation) {
	mode := "UNKNOWN"
	result := SchedulerObservation{RecordedCheck: "UNKNOWN", Registration: "UNKNOWN", AutonomousContinuation: "UNKNOWN"}
	manifest, ok := observedProjectManifest(database, projectID)
	if !ok {
		return mode, result
	}
	switch manifest.DispatchMode {
	case "MANUAL", "CANARY", "ACTIVE", "PAUSED":
		mode = manifest.DispatchMode
	}
	if manifest.Scheduler == "PASS" {
		result.RecordedCheck = "PASS"
	}
	result.Registration = "NONE_RECORDED"
	result.AutonomousContinuation = "NO_RECURRING_WAKE_RECORDED"
	if manifest.LoopRegistrationPending {
		result.Registration = "WAKE_REGISTRATION_UNCONFIRMED"
		result.AutonomousContinuation = "WAKE_REGISTRATION_REQUIRES_RECONCILIATION"
		result.WakeExpiresAt = manifest.LoopExpiresAt
	} else if manifest.LoopScheduleID != "" {
		result.Registration = "WAKE_RECORDED"
		result.AutonomousContinuation = "COORDINATOR_WAKE_REQUIRES_MODEL_TURN"
		if expires, err := time.Parse(time.RFC3339Nano, manifest.LoopExpiresAt); err == nil {
			result.WakeExpiresAt = expires.UTC().Format(time.RFC3339Nano)
			if !time.Now().Before(expires) {
				result.AutonomousContinuation = "RECORDED_WAKE_LEASE_EXPIRED"
			}
		} else {
			result.AutonomousContinuation = "RECORDED_WAKE_LEASE_UNCONFIRMED"
		}
	} else if manifest.CanaryScheduleID != "" {
		result.Registration = "CANARY_RECORDED"
	}
	return mode, result
}

// ObservedReviewArtifactRoot derives the protected read root from this worker
// server's installed database and project binding, never from a tool input.
func ObservedReviewArtifactRoot(database, projectID string) (string, error) {
	m, ok := observedProjectManifest(database, projectID)
	if !ok {
		return "", errors.New("worker artifact read requires the installed project binding")
	}
	return (CoordinatorBinding{Manifest: m, Database: filepath.Join(m.StateRoot, "agent-harness.db")}).ReviewArtifactRoot()
}

// ObservedWorkerProjectRoot rechecks the installation before a worker reads
// an accepted Git blob through the locally approved executable.
func ObservedWorkerProjectRoot(database, projectID string) (string, error) {
	m, ok := observedProjectManifest(database, projectID)
	if !ok {
		return "", errors.New("worker Git read requires the installed project binding")
	}
	binding, err := BindCoordinator(m.ProjectRoot)
	if err != nil || binding.Manifest.ProjectID != projectID || !samePath(database, binding.Database) {
		return "", errors.New("worker Git project root does not match the installed database")
	}
	return binding.Manifest.ProjectRoot, nil
}

func observedProjectManifest(database, projectID string) (Manifest, bool) {
	path, err := filepath.Abs(database)
	if err != nil || filepath.Base(path) != "agent-harness.db" || requireDirectCoordinatorPath(path) != nil {
		return Manifest{}, false
	}
	state := filepath.Dir(path)
	manifest := filepath.Join(state, "manifest.json")
	if requireDirectCoordinatorPath(manifest) != nil {
		return Manifest{}, false
	}
	info, err := os.Stat(manifest)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return Manifest{}, false
	}
	m, err := readManifest(manifest)
	if err != nil || m.ProjectID != projectID || !samePath(m.StateRoot, state) {
		return Manifest{}, false
	}
	return m, true
}

func BindCoordinator(projectRoot string) (CoordinatorBinding, error) {
	root, err := canonicalRoot(projectRoot)
	if err != nil {
		return CoordinatorBinding{}, err
	}
	if err := requireDirectCoordinatorPath(root); err != nil {
		return CoordinatorBinding{}, err
	}
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		base = os.TempDir()
	}
	state, err := filepath.Abs(filepath.Join(base, "AgentHarness", "instances", filepath.Base(root)))
	if err != nil {
		return CoordinatorBinding{}, err
	}
	if err := requireDirectCoordinatorPath(state); err != nil {
		return CoordinatorBinding{}, err
	}
	if containsPath(root, state) || containsPath(state, root) {
		return CoordinatorBinding{}, errors.New("coordinator state and project directories must be separate")
	}
	manifestPath := filepath.Join(state, "manifest.json")
	if err := requireDirectCoordinatorPath(manifestPath); err != nil {
		return CoordinatorBinding{}, err
	}
	info, err := os.Stat(manifestPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return CoordinatorBinding{}, errors.New("invalid coordinator manifest file")
	}
	m, err := readManifest(manifestPath)
	if err != nil {
		return CoordinatorBinding{}, err
	}
	if !samePath(m.ProjectRoot, root) || !samePath(m.StateRoot, state) {
		return CoordinatorBinding{}, errors.New("manifest does not match the coordinator project and state directories")
	}
	database := filepath.Join(state, "agent-harness.db")
	if err := requireDirectCoordinatorPath(database); err != nil {
		return CoordinatorBinding{}, err
	}
	info, err = os.Stat(database)
	if err != nil || !info.Mode().IsRegular() {
		return CoordinatorBinding{}, errors.New("coordinator database must be a regular file")
	}
	return CoordinatorBinding{Manifest: m, Database: database}, nil
}

func (b CoordinatorBinding) ApprovedSession() (string, error) {
	session := b.Manifest.CoordinatorSession
	if session == "" || !slices.Contains(b.Manifest.ApprovedSessions, session) {
		return "", errors.New("coordinator control requires an explicitly approved enrollment")
	}
	return session, nil
}

func (b CoordinatorBinding) ReviewArtifactRoot() (string, error) {
	state := filepath.Dir(b.Database)
	expected := filepath.Join(filepath.Dir(state), "..", "artifacts", filepath.Base(state))
	if !samePath(expected, b.Manifest.ArtifactRoot) {
		return "", errors.New("review artifact root does not match the installed project")
	}
	if err := requireDirectCoordinatorPath(expected); err != nil {
		return "", err
	}
	return expected, nil
}

func (b CoordinatorBinding) Workspace(version int) string {
	return filepath.Join(filepath.Dir(b.Database), fmt.Sprintf("coordinator-%d", version))
}

func (b CoordinatorBinding) CheckWorkspace(version int) error {
	expected := b.Workspace(version)
	if err := requireDirectCoordinatorPath(expected); err != nil {
		return err
	}
	current, err := os.Getwd()
	if err != nil {
		return err
	}
	if !samePath(expected, current) {
		return errors.New("coordinator MCP must start in the delegated workspace")
	}
	return nil
}

func (b CoordinatorBinding) PrepareWorkspace(version int) (string, error) {
	if version < 1 {
		return "", errors.New("invalid coordinator grant version")
	}
	workspace := b.Workspace(version)
	configDir := filepath.Join(workspace, ".codex")
	for _, dir := range []string{workspace, configDir} {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if err := requireDirectCoordinatorPath(dir); err != nil {
			return "", err
		}
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	state := filepath.Dir(b.Database)
	stateBase := filepath.Dir(filepath.Dir(filepath.Dir(state)))
	config := fmt.Sprintf("[mcp_servers.agent_harness_control]\ncommand = %q\nargs = [\"mcp\", \"--coordinator-root\", %q, \"--grant-version\", \"%d\"]\ncwd = %q\nenv = { LOCALAPPDATA = %q }\n",
		executable, b.Manifest.ProjectRoot, version, workspace, stateBase)
	path := filepath.Join(configDir, "config.toml")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		if err := requireDirectCoordinatorPath(path); err != nil {
			return "", err
		}
		current, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer current.Close()
		data, err := io.ReadAll(io.LimitReader(current, int64(len(config)+1)))
		if err != nil || string(data) != config {
			return "", errors.New("coordinator MCP configuration exists and differs")
		}
		return workspace, nil
	}
	if err != nil {
		return "", err
	}
	_, writeErr := io.WriteString(file, config)
	return workspace, errors.Join(writeErr, file.Close())
}

func requireDirectCoordinatorPath(path string) error {
	if runtime.GOOS == "windows" {
		volume := filepath.VolumeName(path)
		if len(volume) != 2 || volume[1] != ':' || strings.Contains(path[len(volume):], ":") {
			return errors.New("coordinator path must be on a local drive")
		}
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	if !samePath(path, resolved) {
		return errors.New("coordinator path resolves outside its declared location")
	}
	return nil
}

func containsPath(root, other string) bool {
	relative, err := filepath.Rel(root, other)
	return err == nil && filepath.IsLocal(relative)
}
