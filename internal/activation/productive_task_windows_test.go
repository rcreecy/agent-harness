//go:build windows

package activation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/nativequeue"
	"agent-harness/internal/store"
	"github.com/coder/websocket"
	"golang.org/x/sys/windows"
)

const productiveTaskSentinel = "AGENT_HARNESS_MCP_OK"
const productiveTaskProcess = "AGENT_HARNESS_PRODUCTIVE_MCP_TEST_CHILD"
const productiveTaskPreflight = "AGENT_HARNESS_PRODUCTIVE_MCP_PREFLIGHT"
const productiveTaskApprovalTrial = "AGENT_HARNESS_PRODUCTIVE_MCP_APPROVAL_TRIAL"
const productiveTaskConsoleHelper = "AGENT_HARNESS_PRODUCTIVE_MCP_CONSOLE_HELPER"
const productiveTaskReadyFile = "AGENT_HARNESS_PRODUCTIVE_MCP_READY_FILE"
const productiveTaskApprovalBoundary = "AGENT_HARNESS_PRODUCTIVE_MCP_APPROVAL_BOUNDARY"
const productiveTaskArtifactGit = "AGENT_HARNESS_PRODUCTIVE_MCP_ARTIFACT_GIT"
const productiveTaskRecovery = "AGENT_HARNESS_PRODUCTIVE_MCP_RECOVERY"
const productiveSpecialistExamples = "AGENT_HARNESS_PRODUCTIVE_SPECIALIST_EXAMPLES"
const productiveTaskWriter = "AGENT_HARNESS_PRODUCTIVE_MCP_WRITER"
const snapshotReviewerPolicyProbe = "AGENT_HARNESS_SNAPSHOT_REVIEWER_POLICY_PROBE"
const freshWriterProbe = "AGENT_HARNESS_MXC_FRESH_WRITER_PROBE"
const freshPreclaimProbe = "preclaim"
const freshNativeRetryProbe = "native-retry"
const freshPolicyMismatchProbe = "AGENT_HARNESS_FRESH_POLICY_MISMATCH_PROBE"
const freshParallelGit = "parallel-git"
const productiveFreshWriter = "fresh-writer"
const productiveFreshHandoff = "fresh-handoff"
const productiveFreshDelivery = "fresh-delivery"
const productiveFreshOpenEnded = "fresh-open-ended"
const productiveFreshApprovalTimeout = 6 * time.Minute
const productiveHeadlessHandoffTimeout = 3 * time.Minute
const productiveHeadlessClaimPolicy = "AGENT_HARNESS_PRODUCTIVE_HEADLESS_CLAIM_POLICY"
const anonymousHeadlessPolicy = "anonymous-headless-policy"
const signedInTransportRecovery = "signed-in-transport-recovery"
const signedInTransportAttended = "AGENT_HARNESS_SIGNED_IN_TRANSPORT_ATTENDED"

// TestProductiveHarnessTask requires separate authorization for one reviewer
// turn and trust for its one disposable generated project MCP registration.
func productiveDirectFreshWriter(writerMode, approvalMode string) bool {
	return approvalMode == "direct" && productiveFreshWriterMode(writerMode)
}

func productiveHeadlessHandoff(writerMode, approvalMode string) bool {
	return writerMode == productiveFreshHandoff && approvalMode == ""
}

func productiveAnonymousClaimHandoff(preflight, recovery, mode string) bool {
	return preflight == "anonymous" && recovery == "workspace-writers" && mode == "handoff"
}

func productiveFreshWriterMode(mode string) bool {
	return mode == productiveFreshWriter || mode == productiveFreshHandoff || productiveFreshDeliveryMode(mode)
}

func mixedOpenEndedFixture() bool {
	return os.Getenv(freshWriterProbe) == freshOpenEndedRepair && os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "mixed"
}

func reboundValidatorFixture() bool {
	mode := os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE")
	return os.Getenv(freshWriterProbe) == freshOpenEndedRepair && (mode == "rebound" || mode == "rebound-explicit")
}

func productiveFreshDeliveryMode(mode string) bool {
	return mode == productiveFreshDelivery || mode == productiveFreshOpenEnded
}

func TestProductiveHarnessTask(t *testing.T) {
	if mode := os.Getenv(productiveTaskConsoleHelper); mode == "anonymous" || mode == "visible" {
		productiveReviewerConsoleHelper(t, mode)
		return
	}
	if os.Getenv("AGENT_HARNESS_PRODUCTIVE_MCP_TEST") != "1" {
		t.Skip("signed-in Harness Queue/MCP test requires explicit opt-in and a disposable authenticated profile")
	}
	preflight := os.Getenv(productiveTaskPreflight)
	signedInLoss := preflight == signedInTransportRecovery
	attendedLoss := os.Getenv(signedInTransportAttended)
	if attendedLoss != "" && (!signedInLoss || attendedLoss != "1") {
		t.Fatal("attended transport recovery requires the exact signed-in loss selector")
	}
	if preflight != "" && !productiveTaskAnonymous(preflight) && preflight != "signed-in" && preflight != "signed-in-terminal" && preflight != "native-budget" && !signedInLoss {
		t.Fatal("unsupported disposable MCP preflight")
	}
	if signedInLoss && (os.Getenv("AGENT_HARNESS_SIGNED_IN_TRANSPORT_LOSS") != "1" || os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS") != "1" ||
		os.Getenv(productiveTaskRecovery) != "workspace-writers" || os.Getenv(freshWriterProbe) != "recovery" || os.Getenv(productiveTaskArtifactGit) == "" ||
		os.Getenv(productiveTaskWriter) != "" || os.Getenv(productiveHeadlessClaimPolicy) != "" || os.Getenv(snapshotReviewerPolicyProbe) != "" || conflictingProductiveHeadlessFixture() != "") {
		t.Fatal("signed-in loss requires the exact one-reviewer recovery selector without permission overrides")
	}
	trialSetting := os.Getenv(productiveTaskApprovalTrial)
	if trialSetting != "" && ((trialSetting != "1" && trialSetting != "direct") || preflight != "") {
		t.Fatal("native approval trial requires a productive run without preflight-only mode")
	}
	approvalTrial := trialSetting != ""
	directTrial := trialSetting == "direct"
	writerTrial := productiveTaskWriterEnabled()
	if productiveHeadlessHandoff(os.Getenv(productiveTaskWriter), trialSetting) {
		if selector := conflictingProductiveHeadlessFixture(); selector != "" {
			t.Fatalf("headless handoff requires %s to be unset", selector)
		}
	}
	if value := os.Getenv(productiveHeadlessClaimPolicy); value != "" &&
		(value != "claim" || (!productiveHeadlessHandoff(os.Getenv(productiveTaskWriter), trialSetting) &&
			preflight != anonymousHeadlessPolicy && !productiveAnonymousClaimHandoff(preflight, os.Getenv(productiveTaskRecovery), os.Getenv(freshWriterProbe)))) {
		t.Fatal("the disposable claim policy requires the signed-in headless probe or an exact anonymous policy fixture")
	}
	if mode := os.Getenv(productiveTaskApprovalBoundary); mode != "" &&
		(mode != "1" || preflight != "" || approvalTrial || writerTrial || os.Getenv(productiveTaskRecovery) != "" || os.Getenv(productiveTaskArtifactGit) != "") {
		t.Fatal("approval-boundary observation requires a single signed-in reviewer with no approval client")
	}
	if os.Getenv(snapshotReviewerPolicyProbe) != "" && (preflight != "anonymous" || os.Getenv(productiveTaskRecovery) != "workspace-writers") {
		t.Fatal("snapshot reviewer policy probe requires the isolated anonymous managed workspace fixture")
	}
	if os.Getenv(freshWriterProbe) != "" && ((preflight != "anonymous" && !signedInLoss) || os.Getenv(productiveTaskRecovery) != "workspace-writers") {
		t.Fatal("fresh writer probe requires the isolated anonymous managed workspace fixture")
	}
	if loss := os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS"); loss != "" && (loss != "1" || (os.Getenv(freshWriterProbe) != "recovery" && os.Getenv(freshWriterProbe) != "writing")) {
		t.Fatal("transport loss requires an isolated anonymous recovery or writing fixture")
	}
	freshWriterApproval := productiveDirectFreshWriter(os.Getenv(productiveTaskWriter), trialSetting)
	if productiveFreshDeliveryMode(os.Getenv(productiveTaskWriter)) && !freshWriterApproval {
		t.Fatal("fresh delivery requires an explicitly selected direct attended trial")
	}
	if writerTrial && ((approvalTrial && !freshWriterApproval) || preflight != "" || os.Getenv(productiveTaskRecovery) != "" || os.Getenv(productiveTaskArtifactGit) == "") {
		t.Fatal("productive writer test requires a signed-in isolated profile and artifact Git")
	}
	if os.Getenv(productiveTaskArtifactGit) != "" && !directTrial && preflight != "anonymous" && preflight != "native-budget" && !writerTrial && !signedInLoss {
		t.Fatal("artifact continuation requires anonymous preflight or the direct native approval trial")
	}
	if preflight == "native-budget" && os.Getenv(productiveTaskArtifactGit) == "" {
		t.Fatal("native budget observation requires the isolated coordinator MCP fixture")
	}
	if mode := os.Getenv(productiveTaskRecovery); mode != "" && ((mode != "1" && mode != "runtime-routes" && mode != "reviewer-interrupt" && mode != "coordinator-replacement" && mode != "writable-worker" && mode != "writer-archive-recovery" && mode != "artifact-continuation" && mode != "runtime-outage" && mode != "workspace-writers") || (preflight != "anonymous" && !signedInLoss) || os.Getenv(productiveTaskArtifactGit) == "") {
		t.Fatal("recovery probes require the anonymous artifact preflight")
	}
	if os.Getenv(productiveTaskProcess) != "1" {
		if approvalTrial && !directTrial && os.Getenv("WT_SESSION") == "" {
			t.Fatal("run the native approval trial inside the operator-visible Windows Terminal session")
		}
		// QueueAtSocket intentionally inherits its caller's environment. Start
		// the test itself with an allowlist so the native queue child inherits
		// only OS essentials and this lab's settings.
		profile := ""
		if !productiveTaskAnonymous(preflight) {
			home, err := os.UserHomeDir()
			if err != nil {
				t.Fatal("cannot establish the ordinary profile path for comparison")
			}
			profile = os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE")
			ordinary := filepath.Join(home, ".codex")
			if requireDirectCoordinatorPath(profile) != nil || containsPath(ordinary, profile) || containsPath(profile, ordinary) {
				t.Fatal("a direct local signed-in profile separate from the ordinary profile is required")
			}
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		timeout := 90 * time.Second
		if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "mixed" || (os.Getenv(freshWriterProbe) == freshOpenEndedIntegration || os.Getenv(freshWriterProbe) == freshOpenEndedRepair) {
			timeout = 145 * time.Second
		}
		if mixedOpenEndedFixture() {
			timeout = 315 * time.Second
		}
		if approvalTrial {
			timeout = 190 * time.Second
		}
		if freshWriterApproval {
			timeout = productiveFreshApprovalTimeout + 10*time.Second
		}
		if productiveHeadlessHandoff(os.Getenv(productiveTaskWriter), trialSetting) {
			timeout = productiveHeadlessHandoffTimeout + 10*time.Second
		}
		if signedInLoss {
			timeout = 100 * time.Second
			if attendedLoss == "1" {
				timeout = 250 * time.Second
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		examples, err := filepath.Abs(filepath.Join("..", "..", "examples", "specialist-profiles.json"))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestProductiveHarnessTask$", "-test.v", "-test.count=1")
		cmd.Env = append(productiveTaskOSEnv(), productiveTaskProcess+"=1", "AGENT_HARNESS_PRODUCTIVE_MCP_TEST=1",
			"TEMP="+os.TempDir(), "TMP="+os.TempDir(),
			productiveTaskPreflight+"="+preflight,
			productiveTaskApprovalTrial+"="+trialSetting,
			productiveHeadlessClaimPolicy+"="+os.Getenv(productiveHeadlessClaimPolicy),
			productiveTaskApprovalBoundary+"="+os.Getenv(productiveTaskApprovalBoundary),
			productiveTaskReadyFile+"="+os.Getenv(productiveTaskReadyFile),
			productiveTaskArtifactGit+"="+os.Getenv(productiveTaskArtifactGit),
			productiveTaskRecovery+"="+os.Getenv(productiveTaskRecovery),
			snapshotReviewerPolicyProbe+"="+os.Getenv(snapshotReviewerPolicyProbe),
			freshWriterProbe+"="+os.Getenv(freshWriterProbe),
			"AGENT_HARNESS_NATIVE_TRANSPORT_LOSS="+os.Getenv("AGENT_HARNESS_NATIVE_TRANSPORT_LOSS"),
			"AGENT_HARNESS_SIGNED_IN_TRANSPORT_LOSS="+os.Getenv("AGENT_HARNESS_SIGNED_IN_TRANSPORT_LOSS"),
			signedInTransportAttended+"="+attendedLoss,
			freshPolicyMismatchProbe+"="+os.Getenv(freshPolicyMismatchProbe),
			"AGENT_HARNESS_MXC_RETIREMENT_PROBE="+os.Getenv("AGENT_HARNESS_MXC_RETIREMENT_PROBE"),
			"AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE="+os.Getenv("AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE"),
			"AGENT_HARNESS_MXC_CAPTURE_REPLACEMENT_PROBE="+os.Getenv("AGENT_HARNESS_MXC_CAPTURE_REPLACEMENT_PROBE"),
			"AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE="+os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE"),
			"AGENT_HARNESS_REVIEW_CONTINUATION_PROBE="+os.Getenv("AGENT_HARNESS_REVIEW_CONTINUATION_PROBE"),
			"AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE="+os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE"),
			"AGENT_HARNESS_MXC_WORKTREE_PREPARATION_PROBE="+os.Getenv("AGENT_HARNESS_MXC_WORKTREE_PREPARATION_PROBE"),
			"AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE="+os.Getenv("AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE"),
			"AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE="+os.Getenv("AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE"),
			productiveTaskWriter+"="+os.Getenv(productiveTaskWriter),
			productiveSpecialistExamples+"="+examples,
			"AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE="+profile,
			"AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX="+os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX"),
			"AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS="+os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"))
		if writerTrial || productiveTaskWritableRecovery() {
			home, err := os.UserHomeDir()
			if err != nil || !filepath.IsAbs(home) {
				t.Fatal("writable worker preflight requires an observed local user profile path")
			}
			cmd.Env = append(cmd.Env, "USERPROFILE="+home)
		}
		if approvalTrial || preflight == "signed-in-terminal" || attendedLoss == "1" {
			// The test's diagnostics are redirected by the launcher. The TUI
			// uses explicit input and display handles on the attached terminal.
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			err = cmd.Run()
		} else {
			var output []byte
			output, err = cmd.CombinedOutput()
			t.Logf("%s", bytes.TrimSpace(output))
		}
		if err != nil {
			t.Fatalf("isolated Queue/MCP test ended unsuccessfully: %v", err)
		}
		return
	}
	productiveTaskRun(t, preflight, approvalTrial)
}

func productiveTaskAnonymous(preflight string) bool {
	return preflight == "anonymous" || preflight == "anonymous-tui" || preflight == anonymousHeadlessPolicy
}

func productiveTaskOSEnv() []string {
	env := []string{}
	for _, name := range []string{"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATH", "PATHEXT"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func productiveTaskRun(t *testing.T, preflight string, approvalTrial bool) {
	t.Helper()
	signedInLoss := preflight == signedInTransportRecovery
	profile := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_PROFILE")
	codex := os.Getenv("AGENT_HARNESS_NATIVE_INSPECT_TEST_CODEX")
	harness := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS")
	if nativecontrol.ValidateExecutable(codex) != nil || nativecontrol.ValidateExecutable(harness) != nil || samePath(codex, harness) {
		t.Fatal("the bounded probe requires explicit distinct Codex and freshly built Harness executables")
	}
	lab, err := os.MkdirTemp("", "ahp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if samePath(filepath.Dir(lab), os.TempDir()) && strings.HasPrefix(filepath.Base(lab), "ahp-") {
			for attempt := range 6 {
				if err := os.RemoveAll(lab); err == nil {
					return
				}
				if attempt < 5 {
					time.Sleep(200 * time.Millisecond)
				}
			}
			t.Errorf("disposable Queue/MCP lab cleanup failed for %s", lab)
		}
	})
	workspace, socketDir, appData := filepath.Join(lab, "repo"), filepath.Join(lab, "s"), filepath.Join(lab, "appdata")
	for _, dir := range []string{workspace, socketDir, appData} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := productiveTaskPrivateDirectory(socketDir); err != nil {
		t.Fatal(err)
	}
	if productiveTaskAnonymous(preflight) {
		profile = filepath.Join(lab, "empty-profile")
		if err := os.Mkdir(profile, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if signedInLoss {
		for _, name := range []string{"AGENTS.md", "AGENTS.override.md"} {
			if _, err := os.Lstat(filepath.Join(profile, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("signed-in loss requires a profile without global instructions")
			}
		}
		configPath := filepath.Join(profile, "config.toml")
		if info, err := os.Lstat(configPath); err == nil {
			if !info.Mode().IsRegular() || info.Size() > 1024 || requireDirectCoordinatorPath(configPath) != nil {
				t.Fatal("signed-in loss requires an isolated direct, bounded profile configuration")
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		before, err := os.ReadFile(configPath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if config := strings.TrimSpace(strings.ReplaceAll(string(before), "\r\n", "\n")); config != "" && config != "[tui]\nscreen_reader_detection_done = true" {
			t.Fatal("signed-in loss requires the preverified minimal observation profile configuration")
		}
		t.Cleanup(func() {
			after, readErr := os.ReadFile(configPath)
			if (err == nil) != (readErr == nil) || (readErr != nil && !errors.Is(readErr, os.ErrNotExist)) || !bytes.Equal(before, after) {
				t.Error("retained signed-in profile config changed during loss qualification")
			}
		})
	}
	t.Chdir(workspace)
	for key, value := range map[string]string{"LOCALAPPDATA": appData, "APPDATA": appData, "CODEX_HOME": profile, "TEMP": lab, "TMP": lab} {
		old, present := os.LookupEnv(key)
		if err := os.Setenv(key, value); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if present {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
	timeout := 82 * time.Second
	if os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE") == "mixed" || (os.Getenv(freshWriterProbe) == freshOpenEndedIntegration || os.Getenv(freshWriterProbe) == freshOpenEndedRepair) {
		timeout = 135 * time.Second
	}
	if mixedOpenEndedFixture() {
		timeout = 305 * time.Second
	}
	if approvalTrial {
		timeout = 180 * time.Second
		if productiveDirectFreshWriter(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial)) {
			timeout = productiveFreshApprovalTimeout
		}
	}
	if productiveHeadlessHandoff(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial)) {
		timeout = productiveHeadlessHandoffTimeout
	}
	if signedInLoss && os.Getenv(signedInTransportAttended) == "1" {
		timeout = 240 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	bootstrap := exec.CommandContext(ctx, harness, "bootstrap", "--project-root", workspace, "--profile", "disposable")
	bootstrap.Dir = workspace
	if err := bootstrap.Run(); err != nil {
		t.Fatal("fresh Harness executable did not bootstrap the disposable MCP project")
	}
	manifest, err := Load(workspace)
	if err != nil || manifest.ProjectID == "" || !samePath(manifest.ProjectRoot, workspace) {
		t.Fatal("bootstrap did not create the exact disposable project")
	}
	tools, _ := json.Marshal(productiveTaskCatalogTools())
	config, err := os.OpenFile(filepath.Join(workspace, ".codex", "config.toml"), os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal("generated disposable MCP config unavailable")
	}
	_, err = fmt.Fprintf(config, "enabled_tools = %s\n", tools)
	if errors.Join(err, config.Close()) != nil {
		t.Fatal("could not restrict the disposable MCP catalog to the authorized tools")
	}
	if os.Getenv(productiveTaskRecovery) == "workspace-writers" && !signedInLoss {
		workerConfig := fmt.Sprintf("[mcp_servers.agent_harness]\ncommand = %q\nargs = [\"mcp\", \"--project\", %q, \"--db\", %q]\ncwd = %q\nenabled_tools = [\"task_delivery_status\", \"task_complete_native_handoff\"]\n",
			harness, manifest.ProjectID, filepath.Join(manifest.StateRoot, "agent-harness.db"), filepath.Dir(harness))
		if err := os.WriteFile(filepath.Join(profile, "config.toml"), []byte(workerConfig), 0600); err != nil {
			t.Fatal(err)
		}
	}
	artifactGit := os.Getenv(productiveTaskArtifactGit)
	var artifactRevision, artifactDigest string
	trustedProjects := fmt.Sprintf(`%q={trust_level="trusted"}`, workspace)
	stableWriting := os.Getenv(freshWriterProbe) == "writing"
	if stableWriting {
		for _, folder := range []string{"coordinator-stable-" + stableWritingAnchor, "coordinator-5"} {
			trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, filepath.Join(manifest.StateRoot, folder))
		}
	}
	if artifactGit != "" {
		artifactRevision, artifactDigest = prepareProductiveArtifact(t, ctx, artifactGit, workspace)
		coordinatorWorkspace := filepath.Join(manifest.StateRoot, "coordinator-2")
		trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, coordinatorWorkspace)
		if mode := os.Getenv(productiveTaskRecovery); mode == "coordinator-replacement" || mode == "writer-archive-recovery" ||
			os.Getenv(productiveTaskWriter) == "worktree-coordinator-replacement" || os.Getenv(productiveTaskWriter) == productiveReplacementSuccessor ||
			os.Getenv(freshWriterProbe) == "recovery" || isCaptureRepairFixture(os.Getenv(freshWriterProbe)) ||
			os.Getenv(freshWriterProbe) == "steering" || os.Getenv(freshWriterProbe) == "replacement-handoff" ||
			os.Getenv(freshWriterProbe) == freshParallelGit {
			replacementWorkspace := filepath.Join(manifest.StateRoot, "coordinator-4")
			trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, replacementWorkspace)
		}
		if os.Getenv(freshWriterProbe) == "replacement-handoff" {
			trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, filepath.Join(manifest.StateRoot, "coordinator-6"))
		}
		if os.Getenv(productiveTaskWriter) == productiveReviewSuccessor {
			trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, filepath.Join(manifest.StateRoot, "coordinator-3"))
		}
		if os.Getenv("AGENT_HARNESS_MXC_RETIREMENT_PROBE") == "1" && os.Getenv(productiveTaskRecovery) == "workspace-writers" {
			recoveryWorkspace := filepath.Join(manifest.StateRoot, "coordinator-3")
			trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, recoveryWorkspace)
		}
		if os.Getenv(productiveTaskRecovery) == "workspace-writers" &&
			(os.Getenv("AGENT_HARNESS_MXC_PRESERVED_CLEANUP_PROBE") == "1" || os.Getenv("AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE") == "1" ||
				os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE") == "replacement" || os.Getenv("AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE") == "adopted-pool" ||
				os.Getenv("AGENT_HARNESS_REVIEW_CONTINUATION_PROBE") == "replacement" || os.Getenv("AGENT_HARNESS_REVIEW_CONTINUATION_PROBE") == "replacement-reserved") {
			cleanupWorkspace := filepath.Join(manifest.StateRoot, "coordinator-4")
			trustedProjects += fmt.Sprintf(`,%q={trust_level="trusted"}`, cleanupWorkspace)
		}
	}
	socket := filepath.Join(socketDir, "a.sock")
	args := []string{"app-server", "--listen", "unix://" + socket,
		"--disable", "apps", "--disable", "plugins", "--disable", "hooks", "-c", `cli_auth_credentials_store="file"`,
		"-c", `forced_login_method="chatgpt"`, "-c", `model_provider="openai"`, "-c", `model_reasoning_effort="low"`,
		"-c", `web_search="disabled"`, "-c", `project_doc_max_bytes=0`,
		// A TOML inline table preserves the exact Windows path as one key. The
		// CLI's dotted key handling can split or retain quotes in path segments.
		"-c", "projects={" + trustedProjects + "}"}
	if productiveFreshDeliveryMode(os.Getenv(productiveTaskWriter)) || (isCaptureRepairFixture(os.Getenv(freshWriterProbe)) && !mixedOpenEndedFixture()) {
		// The review and repair sequence can outlast the default idle unload window. The native
		// background-terminal inventory needs a loaded thread. Retain it only
		// inside this disposable server, which exits at the trial deadline.
		args = append(args, "-c", fmt.Sprintf("thread_unload_delay_secs=%d", timeout/time.Second+1))
	}
	if productiveTaskAnonymous(preflight) {
		args = append(args, "-c", `openai_base_url="http://127.0.0.1:0/v1"`, "-c", `chatgpt_base_url="http://127.0.0.1:0/backend-api/"`)
	}
	headlessPolicyOnly := preflight == anonymousHeadlessPolicy
	headlessHandoff := productiveHeadlessHandoff(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial))
	anonymousClaim := os.Getenv(productiveHeadlessClaimPolicy) == "claim" &&
		productiveAnonymousClaimHandoff(preflight, os.Getenv(productiveTaskRecovery), os.Getenv(freshWriterProbe))
	mcpArgs := productiveClaimMCPArgs(manifest.ProjectID, filepath.Join(manifest.StateRoot, "agent-harness.db"))
	if productiveWorktreeWriters() || headlessPolicyOnly || anonymousClaim || signedInLoss {
		policy := ""
		if os.Getenv(productiveHeadlessClaimPolicy) == "claim" {
			policy = `,default_tools_approval_mode="writes",tools={task_complete_native_handoff={approval_mode="approve"}}`
		}
		argv, err := json.Marshal(mcpArgs)
		if err != nil {
			t.Fatal(err)
		}
		args = append(args, "-c", fmt.Sprintf(`mcp_servers={agent_harness={command=%q,args=%s,cwd=%q,enabled_tools=["task_delivery_status","task_complete_native_handoff"]%s}}`,
			harness, argv, filepath.Dir(harness), policy))
	}
	if productiveTaskWritableRecovery() || productiveTaskWriterEnabled() {
		args = append(args, "-c", `windows.sandbox="mxc"`, "-c", "sandbox_workspace_write.network_access=false",
			"-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true")
	}
	server := exec.CommandContext(ctx, codex, args...)
	server.Dir = workspace
	server.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	var startup productiveTaskStartupLog
	server.Stderr = &startup
	if err := server.Start(); err != nil {
		t.Fatal("disposable signed-in App Server did not start")
	}
	serverExit := make(chan error, 1)
	go func() { serverExit <- server.Wait() }()
	serverReaped := false
	defer func() {
		_ = server.Process.Kill()
		if !serverReaped {
			<-serverExit
		}
	}()
	for ready := time.Now().Add(5 * time.Second); nativecontrol.ValidateControlSocket(socket) != nil; {
		select {
		case <-serverExit:
			serverReaped = true
			t.Fatalf("disposable App Server exited before listening (%s)", startup.classification())
		default:
		}
		if time.Now().After(ready) {
			t.Fatal("disposable App Server did not open its private socket")
		}
		time.Sleep(25 * time.Millisecond)
	}
	observer, err := connectProductiveTaskObserver(ctx, socket, profile, productiveTaskAnonymous(preflight))
	if err != nil {
		t.Fatal(err)
	}
	defer observer.conn.CloseNow()
	if headlessHandoff || headlessPolicyOnly || anonymousClaim {
		if err := checkProductiveHeadlessClaimPolicy(ctx, observer, workspace, harness, mcpArgs); err != nil {
			t.Fatal(err)
		}
		t.Log("effective Codex policy confirmed the project-bound two-tool allowlist and a single preauthorized claim tool")
		if headlessPolicyOnly {
			return
		}
	}
	coordinator, err := nativecontrol.ProvisionPaused(ctx, socket, workspace)
	if err != nil || coordinator.State != nativecontrol.Observed {
		t.Fatalf("disposable native coordinator provision was not confirmed (%s)", coordinator.Reason)
	}
	enrollment, err := SelfEnroll(manifest, coordinator.ThreadID, core.RoleCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Approve(manifest, enrollment.Code); err != nil {
		t.Fatal(err)
	}
	binding, err := BindCoordinator(workspace)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	plan, err := db.IssueCoordinatorInitializationGrant(binding.Manifest.ProjectID, coordinator.ThreadID, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorInitializeMission(plan, "lab-plan", "Verify one disposable signed-in reviewer receipt and handoff"); err != nil {
		t.Fatal(err)
	}
	fixture := binding.Manifest
	fixture.DispatchMode, fixture.RollbackOwner = "ACTIVE", "fixture operator;procedure=stop the disposable server"
	fixture.CanaryVerified, fixture.TaskCanaryVerified = true, true
	fixture.NativeDelivery, fixture.Scheduler = "PASS", "PASS"
	// The artifact mode exercises the actual coordinator executable and MCP
	// entry point. Only its disposable activation prerequisites are fixtures.
	var grant store.CoordinatorGrant
	var control *productiveTaskObserver
	var statusControl *productiveTaskObserver
	if artifactGit == "" {
		grant, err = db.IssueCoordinatorRuntimeGrant(plan.ProjectID, plan.MissionID, plan.SessionID, plan.Version, 1, codex, socket)
	} else {
		var stableConfig []byte
		if stableWriting {
			fixture.StableWorkspaceAnchor = stableWritingAnchor
			plan, binding, control = openStableWritingFixture(t, ctx, harness, socket, profile, fixture, db, plan)
			stableConfig, err = os.ReadFile(filepath.Join(binding.Workspace(plan.Version), ".codex", "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
		}
		grant = prepareProductiveArtifactGrant(t, ctx, harness, codex, socket, artifactGit, fixture, plan, artifactRevision)
		if stableWriting {
			after, err := os.ReadFile(filepath.Join(binding.Workspace(grant.Version), ".codex", "config.toml"))
			if err != nil || !bytes.Equal(stableConfig, after) {
				t.Fatalf("grant rotation changed the linked MCP configuration: %v", err)
			}
			adoptStableWritingGrant(t, ctx, control, grant)
		} else {
			control = connectProductiveArtifactCoordinator(t, ctx, socket, profile, binding.Workspace(grant.Version), productiveTaskAnonymous(preflight))
		}
		t.Logf("native MCP caller %s accessed the workspace delegated to coordinator %s", control.threadID, grant.SessionID)
		if approvalTrial && !productiveDirectFreshWriter(os.Getenv(productiveTaskWriter), os.Getenv(productiveTaskApprovalTrial)) {
			statusControl = connectProductiveArtifactCoordinator(t, ctx, socket, profile, binding.Workspace(grant.Version), false)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(productiveTaskRecovery) == "writable-worker" {
		checkNativeCoordinatorWritableWorker(t, ctx, binding, grant, control)
		return
	}
	if os.Getenv(productiveTaskRecovery) == "workspace-writers" {
		if os.Getenv(freshWriterProbe) == freshParallelGit {
			checkFreshParallelGit(t, ctx, harness, artifactGit, binding, db, grant, control)
			return
		}
		if os.Getenv(freshWriterProbe) == "steering" {
			checkFreshWorkstreamSteering(t, ctx, harness, artifactGit, binding, db, grant, control, artifactRevision)
			return
		}
		if os.Getenv(freshWriterProbe) == "writing" {
			checkFreshTechnicalWriting(t, ctx, harness, artifactGit, binding, db, grant, control, artifactRevision)
			return
		}
		if mode := os.Getenv(freshWriterProbe); mode == "review" || mode == "recovery" {
			checkNativeFreshReviewer(t, ctx, harness, artifactGit, binding, db, grant, control, artifactRevision, lab, appData)
			return
		}
		if mode := os.Getenv(freshWriterProbe); mode == "1" || mode == "handoff" || isOpenEndedFixture(mode) || isCaptureRepairFixture(mode) || mode == "replacement-handoff" || mode == freshPreclaimProbe || mode == freshNativeRetryProbe {
			checkNativeFreshWriter(t, ctx, binding, grant, control, lab, appData, true)
			return
		}
		if os.Getenv(snapshotReviewerPolicyProbe) == "1" {
			checkNativeSnapshotReviewerPolicy(t, ctx, harness, artifactGit, binding, grant, control, profile, artifactRevision)
			return
		}
		if mode := os.Getenv("AGENT_HARNESS_REVIEW_CONTINUATION_PROBE"); mode == "1" || mode == "replacement" || mode == "replacement-reserved" {
			checkNativeReviewContinuation(t, ctx, harness, artifactGit, binding, grant, control, artifactRevision, false)
			return
		}
		if mode := os.Getenv("AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE"); mode == "1" || mode == "single" {
			checkNativeIntegrationContinuation(t, ctx, harness, artifactGit, binding, grant, control, artifactRevision)
			return
		}
		checkNativeCoordinatorWorkspaceWriters(t, ctx, harness, artifactGit, binding, grant, control, artifactRevision)
		return
	}
	if os.Getenv(productiveTaskRecovery) == "writer-archive-recovery" {
		checkNativeWriterArchiveRecovery(t, ctx, harness, binding, grant, control)
		return
	}
	if productiveTaskWriterEnabled() {
		if mode := os.Getenv(productiveTaskWriter); productiveFreshWriterMode(mode) {
			checkNativeFreshWriter(t, ctx, binding, grant, control, lab, appData, false)
			return
		}
		if os.Getenv(productiveTaskWriter) == productiveCaptureReview {
			checkProductiveCaptureReview(t, ctx, binding, grant, control)
			return
		}
		if mode := os.Getenv(productiveTaskWriter); mode == productiveReviewSuccessor || mode == productiveReplacementSuccessor {
			checkNativeReviewContinuation(t, ctx, harness, artifactGit, binding, grant, control, artifactRevision, true)
			return
		}
		if productiveWorktreeWriters() {
			checkProductiveWorktreeWriters(t, ctx, harness, artifactGit, binding, grant, control, artifactRevision)
			return
		}
		checkProductiveWriterHandoff(t, ctx, socket, profile, binding, grant, control, observer)
		return
	}
	var reviewer store.NativeWorkerReservation
	if control == nil {
		reviewer, err = ProvisionDelegatedReviewer(binding, grant, "lab-reviewer")
	} else {
		err = callProductiveCoordinator(ctx, control, "coordinator_provision_reviewer", map[string]string{"request_id": "lab-reviewer"}, &reviewer)
	}
	if err != nil || reviewer.State != store.NativeWorkerObserved || reviewer.NativeSessionID == coordinator.ThreadID {
		t.Fatal("bound read-only reviewer provision not observed")
	}
	observer.threadID = reviewer.NativeSessionID
	if err := observer.attach(ctx, workspace); err != nil {
		t.Fatal(err)
	}
	if preflight == "native-budget" {
		observer.budgetOnly = true
		checkNativeBudgetExhaustion(t, ctx, binding, grant, control, observer, reviewer)
		return
	}
	t.Logf("observed disposable reviewer %s and the exact project Harness MCP server (%s)", reviewer.NativeSessionID, observer.discovery)
	if preflight == "anonymous-tui" {
		probeProductiveReviewerTUI(t, codex, socket, workspace, profile, appData, lab, reviewer.NativeSessionID)
	}
	if preflight == "signed-in-terminal" {
		probeDirectReviewerTerminal(t, ctx, codex, socket, workspace, profile, appData, lab, reviewer.NativeSessionID)
		if err := verifyPausedEmptyReviewer(ctx, observer, socket, workspace, reviewer.NativeSessionID); err != nil {
			t.Fatal(err)
		}
	}
	if preflight != "" {
		if control != nil && preflight == "anonymous" {
			checkProductiveMissionPause(t, ctx, control)
			if os.Getenv(productiveTaskRecovery) == "runtime-outage" {
				checkNativeRuntimeOutage(t, ctx, harness, codex, args, binding, grant, control, reviewer, func() {
					if err := server.Process.Kill(); err != nil {
						t.Fatal(err)
					}
					<-serverExit
					serverReaped = true
				})
				return
			}
			if os.Getenv(productiveTaskRecovery) == "1" {
				checkNativeContinuationRestart(t, ctx, socket, profile, codex, binding, grant, reviewer)
				return
			}
			if os.Getenv(productiveTaskRecovery) == "runtime-routes" {
				checkNativeIndependentRoute(t, ctx, socket, binding, grant, control, observer, reviewer)
				return
			}
			if os.Getenv(productiveTaskRecovery) == "reviewer-interrupt" {
				checkNativeCoordinatorReviewerInterrupt(t, ctx, socket, harness, binding, grant, control, observer, reviewer)
				return
			}
			if os.Getenv(productiveTaskRecovery) == "coordinator-replacement" {
				checkNativeCoordinatorReplacement(t, ctx, socket, profile, harness, binding, grant, control, reviewer)
				return
			}
			if os.Getenv(productiveTaskRecovery) == "artifact-continuation" {
				checkNativeArtifactContinuation(t, ctx, socket, profile, binding, grant, control, observer, reviewer, harness, artifactRevision, artifactDigest)
				return
			}
			checkProductiveReviewerRetirement(t, ctx, control, reviewer)
		}
		t.Log("preflight stopped before admitting or dispatching any model turn; this generated workspace is cleaned up")
		return
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("Agent Harness signed-in reviewer fixture receipt")))
	objective := "Use only agent_harness MCP. Call task_delivery_status with directive IDs, then task_complete_native_handoff once with the returned queued_message_id, receipt_digest=" + digest +
		", payload=lab-handoff, kind=TEST, outcome=PASS and digest=same receipt_digest. Never accept, run shell or edit files. Reply exactly " + productiveTaskSentinel + "."
	if len(objective) > 500 {
		t.Fatal("reviewer objective exceeds the product dispatch limit")
	}
	var task, dependent core.Task
	if control == nil {
		task, err = db.CoordinatorAdmitTask(grant, "lab-admit", objective, "TEST", core.RoleReviewer, nil)
	} else {
		_, task, err = db.AdmitCommittedArtifactTask(grant.ProjectID, grant.MissionID, objective, core.RoleReviewer,
			productiveArtifactPath, artifactDigest, nil)
		if err == nil {
			_, dependent, err = db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Dependent verification fixture", "TEST", core.RoleReviewer, []string{task.ID})
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if approvalTrial {
		var terminal windows.Handle
		var closeTerminal func()
		if os.Getenv(productiveTaskApprovalTrial) == "direct" {
			readyFile := os.Getenv(productiveTaskReadyFile)
			if !filepath.IsAbs(readyFile) || filepath.Base(readyFile) != "operator-ready" ||
				requireDirectCoordinatorPath(filepath.Dir(readyFile)) != nil {
				t.Fatal("direct trial needs an exact local operator-ready signal path")
			}
			if _, err := os.Lstat(readyFile); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("direct trial readiness signal must be new")
			}
			terminal, closeTerminal = openDirectReviewerTerminal(t, ctx, codex, socket, workspace, profile, appData, lab, reviewer.NativeSessionID, true)
			defer closeTerminal()
			waitForReviewerOperator(t, ctx, terminal, readyFile, reviewer.NativeSessionID)
			if err := verifyPausedEmptyReviewer(ctx, observer, socket, workspace, reviewer.NativeSessionID); err != nil {
				t.Fatal(err)
			}
		} else {
			var pid uint32
			terminal, pid, closeTerminal, err = startProductiveReviewerTUI(ctx, codex, socket, workspace, profile, appData, lab, reviewer.NativeSessionID)
			if err != nil {
				t.Fatal(err)
			}
			defer closeTerminal()
			fmt.Printf("HARNESS_MCP_TUI_STARTED pid=%d reviewer=%s console=Agent Harness reviewer approval\n", pid, reviewer.NativeSessionID)
		}
		observer.approval = &productiveTaskApproval{terminal: terminal, pending: map[string]string{}, observed: map[string]bool{}}
	}
	// Exercise dispatch through the production selector, durable outbox, and
	// QueueAtSocket. The activation manifest fields are test prerequisites.
	// The test neither configures a scheduler nor verifies activation canaries.
	t.Log("dispatch uses fixture activation gates; scheduler and canaries are outside this probe")
	var delivery map[string]any
	if control == nil {
		delivery, err = ContinueDelegatedMission(fixture, grant, "lab-send-once")
	} else {
		err = callProductiveCoordinator(ctx, control, "coordinator_reconcile", map[string]string{"request_id": "lab-send-once"}, &delivery)
	}
	if err != nil {
		t.Fatalf("one bounded product dispatch did not return a disposition: %v", err)
	}
	assignment, outbox, queuedID := productiveTaskDispatch(t, delivery, task.ID, reviewer.NativeSessionID)
	t.Logf("observed native queue acknowledgement %s for outbox %s, awaiting actual reviewer execution", queuedID, outbox)
	if os.Getenv(productiveTaskApprovalBoundary) == "1" {
		observeProductiveTaskApprovalBoundary(t, ctx, db, grant, observer, assignment, outbox, queuedID)
		return
	}
	approvalReadback := false
	for observer.completed.ID == "" {
		if _, err := observer.receive(ctx); err != nil {
			t.Fatalf("exact reviewer terminal read unavailable after the one dispatch: %v", err)
		}
		if statusControl != nil && !approvalReadback && len(observer.approval.pending) == 1 {
			approvalReadback = true
			readProductiveArtifactApproval(t, ctx, db, statusControl, grant, reviewer.ID, assignment, outbox, queuedID, observer.turnID)
		}
	}
	if observer.started.ID != observer.completed.ID || observer.started.Status != "inProgress" || observer.completed.Status != "completed" {
		t.Fatal("native notification sequence did not confirm a single successfully completed reviewer turn")
	}
	if approvalTrial && (!observer.approval.observed["task_complete_native_handoff"] ||
		observer.approval.resolved != len(observer.approval.observed) || len(observer.approval.pending) != 0) {
		t.Fatalf("reviewer trial did not observe resolved handoff approval and every requested approval: observed=%v resolved=%d",
			observer.approval.observed, observer.approval.resolved)
	}
	status, err := db.StatusForProject(task.ID, grant.ProjectID)
	if err != nil || status["state"] != core.Verifying {
		t.Fatal("store did not observe VERIFYING handoff without acceptance")
	}
	var generationOK bool
	assignment.Generation, generationOK = status["generation"].(int)
	if !generationOK || assignment.Generation < 1 {
		t.Fatal("stored generation unavailable for exact assignment readback")
	}
	t.Logf("observed exact completed reviewer turn %s and durable VERIFYING handoff", observer.completed.ID)
	if err := observer.readback(ctx, workspace, grant.ProjectID, assignment, outbox); err != nil {
		t.Fatal(err)
	}
	receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox)
	if err != nil || receipt["state"] != "DELIVERED" || receipt["queued_message_id"] != queuedID {
		t.Fatal("MCP delivery acknowledgment did not match the native queue ID and durable directive")
	}
	evidenceID := productiveTaskStoreEvidence(t, ctx, binding.Database, grant.ProjectID, assignment, outbox, queuedID, digest)
	t.Logf("observed one exact completed reviewer turn %s, native directive, persisted DELIVERED receipt, VERIFYING handoff and TEST/CLAIM/PASS worker report %s",
		observer.completed.ID, evidenceID)
	if observer.usage != nil {
		t.Logf("observed exact-turn model usage totalTokens=%d inputTokens=%d outputTokens=%d", *observer.usage.Total, *observer.usage.Input, *observer.usage.Output)
	}
	if control != nil {
		verifyProductiveArtifactAndDependency(t, ctx, db, binding.Database, control, grant, task.ID, dependent.ID, status, artifactRevision, artifactDigest, evidenceID)
	}
}

func observeProductiveTaskApprovalBoundary(t *testing.T, ctx context.Context, db *store.Store, grant store.CoordinatorGrant,
	o *productiveTaskObserver, assignment core.Assignment, outbox, queuedID string,
) {
	t.Helper()
	// Status notifications can precede the request. Wait for the actual
	// protocol frame and never respond to a server request in this mode.
	o.classifyApprovalBoundary = true
	for {
		frame, err := o.receive(ctx)
		if !errors.Is(err, errProductiveNativeApproval) {
			if err != nil || o.completed.ID != "" {
				t.Fatalf("native approval boundary was not observed: %v", err)
			}
			continue
		}
		turn, tool, err := o.productiveApprovalRequest(frame)
		if err != nil {
			t.Fatal(err)
		}
		if tool != "task_complete_native_handoff" || o.toolCompletions["task_delivery_status"] != 1 ||
			o.toolCompletions["task_complete_native_handoff"] != 0 {
			t.Fatalf("native approval boundary did not follow one completed delivery read: requested=%s completed=%v", tool, o.toolCompletions)
		}
		status, err := db.StatusForProject(assignment.TaskID, grant.ProjectID)
		assignment.Generation, _ = status["generation"].(int)
		if err != nil || status["state"] != core.Assigned || assignment.Generation < 1 {
			t.Fatal("native approval boundary changed assignment state")
		}
		receipt, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox)
		if err != nil || receipt["state"] != "SUBMITTED_UNKNOWN" || receipt["queued_message_id"] != queuedID {
			t.Fatal("native approval boundary changed the delivery receipt")
		}
		t.Logf("native user approval requested for %s on exact reviewer %s turn %s after %d delivery-status completions; no response sent and delivery remained SUBMITTED_UNKNOWN",
			tool, o.threadID, turn, o.toolCompletions["task_delivery_status"])
		return
	}
}

func startProductiveReviewerTUI(ctx context.Context, codex, socket, workspace, profile, appData, lab, threadID string) (windows.Handle, uint32, func(), error) {
	if nativecontrol.ValidateExecutable(codex) != nil || nativecontrol.ValidateControlSocket(socket) != nil ||
		requireDirectCoordinatorPath(workspace) != nil || !nativequeue.ValidThreadID(threadID) {
		return 0, 0, nil, errors.New("native terminal requires the exact authorized executable, socket, workspace and reviewer")
	}
	executable, command, block, err := productiveReviewerBootstrapConfig(codex, socket, profile, appData, lab, threadID, "visible")
	if err != nil {
		return 0, 0, nil, errors.New("native terminal launch configuration rejected")
	}
	cwd, err := windows.UTF16PtrFromString(workspace)
	if err != nil {
		return 0, 0, nil, err
	}
	var startup windows.StartupInfo
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var process windows.ProcessInformation
	if err := windows.CreateProcess(executable, &command[0], nil, nil, false,
		windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT, &block[0], cwd, &startup, &process); err != nil {
		return 0, 0, nil, errors.New("could not prepare the official native TUI in the attached terminal")
	}
	defer windows.CloseHandle(process.Thread)
	job, err := productiveReviewerTerminalJob(process.Process)
	if err != nil {
		_ = windows.TerminateProcess(process.Process, 1)
		_ = windows.CloseHandle(process.Process)
		return 0, 0, nil, err
	}
	var terminal windows.Handle
	cleanup := func() {
		_ = windows.CloseHandle(job)
		if terminal != 0 {
			_, _ = windows.WaitForSingleObject(terminal, 3000)
			_ = windows.CloseHandle(terminal)
		}
		_, _ = windows.WaitForSingleObject(process.Process, 3000)
		_ = windows.CloseHandle(process.Process)
	}
	if _, err := windows.ResumeThread(process.Thread); err != nil {
		cleanup()
		return 0, 0, nil, errors.New("could not resume the native console helper")
	}
	var pid uint32
	terminal, pid, err = awaitProductiveReviewerTUI(ctx, process, job, codex, lab, threadID)
	if err != nil {
		cleanup()
		return 0, 0, nil, err
	}
	return terminal, pid, cleanup, nil
}

func productiveReviewerBootstrapConfig(codex, socket, profile, appData, lab, reviewer, mode string) (*uint16, []uint16, []uint16, error) {
	testExe, err := os.Executable()
	if err != nil {
		return nil, nil, nil, err
	}
	executable, err := windows.UTF16PtrFromString(testExe)
	if err != nil {
		return nil, nil, nil, err
	}
	command, err := windows.UTF16FromString(windows.ComposeCommandLine([]string{testExe, "-test.run=^TestProductiveHarnessTask$"}))
	if err != nil {
		return nil, nil, nil, err
	}
	env, err := productiveTaskEnvironmentBlock(append(productiveReviewerEnvironment(profile, appData, lab),
		productiveTaskConsoleHelper+"="+mode, "AGENT_HARNESS_TUI_CODEX="+codex, "AGENT_HARNESS_TUI_SOCKET="+socket, "AGENT_HARNESS_TUI_REVIEWER="+reviewer))
	return executable, command, env, err
}

type productiveTUIReadiness struct {
	HelperPID, TerminalPID uint32
	Reviewer               string
	Created                windows.Filetime
}

func productiveReviewerReadinessPath(lab string) string {
	return filepath.Join(lab, "s", "tui-ready.json")
}

func awaitProductiveReviewerTUI(ctx context.Context, helper windows.ProcessInformation, job windows.Handle, codex, lab, reviewer string) (windows.Handle, uint32, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	path := productiveReviewerReadinessPath(lab)
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		file, err := os.Open(path)
		if err == nil {
			data, readErr := io.ReadAll(io.LimitReader(file, 513))
			_ = file.Close()
			var ready productiveTUIReadiness
			if readErr != nil || len(data) > 512 || json.Unmarshal(data, &ready) != nil || ready.HelperPID != helper.ProcessId ||
				ready.TerminalPID == 0 || ready.TerminalPID == helper.ProcessId || ready.Reviewer != reviewer {
				return 0, 0, errors.New("native console readiness record did not match its exact helper and reviewer")
			}
			handle, err := verifyProductiveReviewerTUI(ready, job, codex)
			return handle, ready.TerminalPID, err
		}
		if !errors.Is(err, os.ErrNotExist) {
			return 0, 0, errors.New("native console readiness record unavailable")
		}
		if state, err := windows.WaitForSingleObject(helper.Process, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
			var exit uint32
			_ = windows.GetExitCodeProcess(helper.Process, &exit)
			return 0, 0, fmt.Errorf("native console helper exited before readiness (exit %d)", exit)
		}
		select {
		case <-ctx.Done():
			return 0, 0, errors.New("native console readiness deadline elapsed before dispatch")
		case <-poll.C:
		}
	}
}

func verifyProductiveReviewerTUI(ready productiveTUIReadiness, job windows.Handle, codex string) (windows.Handle, error) {
	var members struct {
		Assigned, Listed uint32
		ProcessIDs       [32]uintptr
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&members)), uint32(unsafe.Sizeof(members)), nil); err != nil ||
		members.Listed != members.Assigned || members.Listed > uint32(len(members.ProcessIDs)) {
		return 0, errors.New("native console job process list unavailable")
	}
	found := false
	for _, pid := range members.ProcessIDs[:members.Listed] {
		if pid == uintptr(ready.TerminalPID) {
			found = true
			break
		}
	}
	if !found {
		return 0, errors.New("official TUI is outside the isolated native console job")
	}
	process, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, ready.TerminalPID)
	if err != nil {
		return 0, errors.New("could not open the exact official TUI process for verification")
	}
	var created, exited, kernel, user windows.Filetime
	var path [4096]uint16
	size := uint32(len(path))
	state, waitErr := windows.WaitForSingleObject(process, 0)
	if waitErr != nil || state != uint32(windows.WAIT_TIMEOUT) || windows.GetProcessTimes(process, &created, &exited, &kernel, &user) != nil ||
		created != ready.Created || windows.QueryFullProcessImageName(process, 0, &path[0], &size) != nil ||
		!samePath(windows.UTF16ToString(path[:size]), codex) {
		_ = windows.CloseHandle(process)
		return 0, errors.New("official TUI process image, creation time or liveness did not match its readiness record")
	}
	return process, nil
}

func productiveReviewerTerminalConfig(codex, socket, workspace, profile, appData, lab, threadID string, anonymous bool) ([]uint16, []uint16, error) {
	command, err := windows.UTF16FromString(windows.ComposeCommandLine(productiveReviewerTerminalArgs(codex, socket, workspace, threadID, anonymous)))
	if err != nil {
		return nil, nil, err
	}
	block, err := productiveTaskEnvironmentBlock(productiveReviewerEnvironment(profile, appData, lab))
	return command, block, err
}

func productiveReviewerTerminalArgs(codex, socket, workspace, threadID string, anonymous bool) []string {
	args := []string{codex, "--remote", "unix://" + socket,
		"-c", fmt.Sprintf(`projects={%q={trust_level="trusted"}}`, workspace),
		"-c", `forced_login_method="chatgpt"`, "-c", `cli_auth_credentials_store="file"`,
		"-c", `sandbox_mode="read-only"`, "-c", `approval_policy="on-request"`, "-c", `approvals_reviewer="user"`,
		"-c", `features.apps=false`, "-c", `features.plugins=false`, "-c", `features.hooks=false`, "-c", `web_search="disabled"`}
	if anonymous {
		args = append(args, "-c", `openai_base_url="http://127.0.0.1:0/v1"`, "-c", `chatgpt_base_url="http://127.0.0.1:0/backend-api/"`)
	}
	return append(args, "resume", threadID)
}

func productiveReviewerEnvironment(profile, appData, lab string) []string {
	return append(productiveTaskOSEnv(), "CODEX_HOME="+profile, "LOCALAPPDATA="+appData, "APPDATA="+appData, "TEMP="+lab, "TMP="+lab)
}

func productiveTaskEnvironmentBlock(env []string) ([]uint16, error) {
	sort.Slice(env, func(i, j int) bool { return strings.ToUpper(env[i]) < strings.ToUpper(env[j]) })
	var block []uint16
	for _, entry := range env {
		encoded, err := windows.UTF16FromString(entry)
		if err != nil {
			return nil, err
		}
		block = append(block, encoded...)
	}
	return append(block, 0), nil
}

func probeProductiveReviewerTUI(t *testing.T, codex, socket, workspace, profile, appData, lab, threadID string) {
	t.Helper()
	executable, command, env, err := productiveReviewerBootstrapConfig(codex, socket, profile, appData, lab, threadID, "anonymous")
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := windows.UTF16PtrFromString(workspace)
	if err != nil {
		t.Fatal(err)
	}
	var inputRead, inputWrite, outputRead, outputWrite windows.Handle
	if err := windows.CreatePipe(&inputRead, &inputWrite, nil, 0); err != nil {
		t.Fatal("could not open anonymous pseudoconsole input pipe")
	}
	defer windows.CloseHandle(inputWrite)
	if err := windows.CreatePipe(&outputRead, &outputWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inputRead)
		t.Fatal("could not open anonymous pseudoconsole output pipe")
	}
	reader := os.NewFile(uintptr(outputRead), "anonymous-native-tui")
	defer reader.Close()
	var console windows.Handle
	err = windows.CreatePseudoConsole(windows.Coord{X: 120, Y: 40}, inputRead, outputWrite, 0, &console)
	_ = windows.CloseHandle(inputRead)
	_ = windows.CloseHandle(outputWrite)
	if err != nil {
		t.Fatal("could not create anonymous Windows pseudoconsole")
	}
	var log productiveTaskStartupLog
	readComplete := make(chan struct{})
	go func() {
		_, _ = io.Copy(&log, reader)
		close(readComplete)
	}()
	defer func() {
		if console != 0 {
			windows.ClosePseudoConsole(console)
		}
	}()
	attributes, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		t.Fatal(err)
	}
	defer attributes.Delete()
	// The Win32 attribute takes the opaque HPCON value itself rather than the
	// address of the HANDLE variable, unlike the list of handles attribute.
	consoleValue := *(*unsafe.Pointer)(unsafe.Pointer(&console))
	if err := attributes.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, consoleValue, unsafe.Sizeof(console)); err != nil {
		t.Fatal(err)
	}
	startup := windows.StartupInfoEx{ProcThreadAttributeList: attributes.List()}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var process windows.ProcessInformation
	err = windows.CreateProcess(executable, &command[0], nil, nil, false,
		windows.CREATE_SUSPENDED|windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &env[0], cwd, &startup.StartupInfo, &process)
	if err != nil {
		t.Fatal("could not start the official Codex TUI inside an anonymous pseudoconsole")
	}
	defer windows.CloseHandle(process.Process)
	defer windows.CloseHandle(process.Thread)
	job, err := productiveReviewerTerminalJob(process.Process)
	if err != nil {
		_ = windows.TerminateProcess(process.Process, 1)
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	if _, err := windows.ResumeThread(process.Thread); err != nil {
		t.Fatal("could not resume the isolated anonymous console host")
	}
	terminal, pid, readyErr := awaitProductiveReviewerTUI(context.Background(), process, job, codex, lab, threadID)
	if terminal != 0 {
		defer windows.CloseHandle(terminal)
	}
	state, err := windows.WaitForSingleObject(process.Process, 7000)
	if err != nil {
		_ = windows.TerminateProcess(process.Process, 1)
		t.Fatal("could not observe the anonymous Codex TUI process")
	}
	var exit uint32
	if state == uint32(windows.WAIT_TIMEOUT) {
		_ = windows.TerminateJobObject(job, 1)
		_, _ = windows.WaitForSingleObject(process.Process, 3000)
	} else {
		_ = windows.GetExitCodeProcess(process.Process, &exit)
	}
	windows.ClosePseudoConsole(console)
	console = 0
	select {
	case <-readComplete:
	case <-time.After(time.Second):
		t.Fatal("anonymous pseudoconsole output did not drain")
	}
	output := regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`).ReplaceAllString(log.buffer.String(), "")
	output = strings.TrimSpace(strings.ReplaceAll(output, lab, "<lab>"))
	if len(output) > 1500 {
		output = output[:1500]
	}
	if readyErr != nil || state == uint32(windows.WAIT_TIMEOUT) || exit != 0 {
		t.Fatalf("anonymous native Codex TUI readiness unavailable (%v, exit %d) terminal output %q", readyErr, exit, output)
	}
	t.Logf("anonymous native Codex TUI readiness verified for process %d with explicit console-device handles; no TUI input or dispatch", pid)
}

func productiveReviewerTerminalJob(process windows.Handle) (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, errors.New("could not create disposable native console job")
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		_ = windows.CloseHandle(job)
		return 0, errors.New("could not bound disposable native console lifetime")
	}
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		_ = windows.CloseHandle(job)
		return 0, errors.New("could not bind the exact console helper process to its disposable job")
	}
	return job, nil
}

func productiveReviewerConsoleHelper(t *testing.T, mode string) {
	t.Helper()
	workspace, err := os.Getwd()
	codex, socket, reviewer := os.Getenv("AGENT_HARNESS_TUI_CODEX"), os.Getenv("AGENT_HARNESS_TUI_SOCKET"), os.Getenv("AGENT_HARNESS_TUI_REVIEWER")
	profile, appData, lab := os.Getenv("CODEX_HOME"), os.Getenv("LOCALAPPDATA"), os.Getenv("TEMP")
	anonymous := mode == "anonymous"
	if err != nil || requireDirectCoordinatorPath(profile) != nil || !samePath(workspace, filepath.Join(lab, "repo")) ||
		!samePath(appData, filepath.Join(lab, "appdata")) || !samePath(socket, filepath.Join(lab, "s", "a.sock")) ||
		!samePath(profile, filepath.Join(lab, "empty-profile")) && anonymous || nativecontrol.ValidateControlSocket(socket) != nil ||
		!nativequeue.ValidThreadID(reviewer) || nativecontrol.ValidateExecutable(codex) != nil {
		t.Fatal("native console helper requires exact disposable bindings")
	}
	openConsole := func(name string) windows.Handle {
		path, _ := windows.UTF16PtrFromString(name)
		security := windows.SecurityAttributes{InheritHandle: 1}
		security.Length = uint32(unsafe.Sizeof(security))
		handle, err := windows.CreateFile(path, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			&security, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatalf("attached console device %s is unavailable", name)
		}
		var mode uint32
		if err := windows.GetConsoleMode(handle, &mode); err != nil {
			_ = windows.CloseHandle(handle)
			t.Fatalf("attached console device %s is not a console handle", name)
		}
		return handle
	}
	input := openConsole("CONIN$")
	defer windows.CloseHandle(input)
	output := openConsole("CONOUT$")
	defer windows.CloseHandle(output)
	executable, _ := windows.UTF16PtrFromString(codex)
	cwd, _ := windows.UTF16PtrFromString(workspace)
	command, env, err := productiveReviewerTerminalConfig(codex, socket, workspace, profile, appData, lab, reviewer, anonymous)
	if err != nil {
		t.Fatal("official native Codex console arguments could not be encoded")
	}
	startup := windows.StartupInfo{Flags: windows.STARTF_USESTDHANDLES, StdInput: input, StdOutput: output, StdErr: output}
	startup.Cb = uint32(unsafe.Sizeof(startup))
	var process windows.ProcessInformation
	if err := windows.CreateProcess(executable, &command[0], nil, nil, true,
		windows.CREATE_UNICODE_ENVIRONMENT, &env[0], cwd, &startup, &process); err != nil {
		t.Fatal("could not start official native Codex with attached console device handles")
	}
	_ = windows.CloseHandle(process.Thread)
	defer windows.CloseHandle(process.Process)
	state, err := windows.WaitForSingleObject(process.Process, 900)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		var exit uint32
		_ = windows.GetExitCodeProcess(process.Process, &exit)
		t.Fatalf("official native Codex exited before console readiness (code %d)", exit)
	}
	pid, err := windows.GetProcessId(process.Process)
	var created, exited, kernel, user windows.Filetime
	if err != nil || pid != process.ProcessId || windows.GetProcessTimes(process.Process, &created, &exited, &kernel, &user) != nil {
		t.Fatal("official native Codex process identity unavailable")
	}
	ready := productiveTUIReadiness{HelperPID: uint32(os.Getpid()), TerminalPID: pid, Reviewer: reviewer, Created: created}
	path := productiveReviewerReadinessPath(lab)
	encoded, _ := json.Marshal(ready)
	if err := os.WriteFile(path+".tmp", encoded, 0600); err != nil || os.Rename(path+".tmp", path) != nil {
		t.Fatal("could not publish exact native console process readiness")
	}
	if anonymous {
		state, err = windows.WaitForSingleObject(process.Process, 3000)
		if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
			t.Fatal("official native Codex exited during its bounded anonymous observation")
		}
		_ = windows.TerminateProcess(process.Process, 1)
		_, _ = windows.WaitForSingleObject(process.Process, 2000)
		return
	}
	_, _ = windows.WaitForSingleObject(process.Process, 180000)
}

type productiveTaskStartupLog struct{ buffer bytes.Buffer }

func (log *productiveTaskStartupLog) Write(data []byte) (int, error) {
	remaining := 8192 - log.buffer.Len()
	if remaining > 0 {
		_, _ = log.buffer.Write(data[:min(remaining, len(data))])
	}
	return len(data), nil
}

func (log *productiveTaskStartupLog) classification() string {
	message := strings.ToLower(log.buffer.String())
	switch {
	case strings.Contains(message, "config") && (strings.Contains(message, "toml") || strings.Contains(message, "missing") || strings.Contains(message, "invalid")):
		return "configuration rejected"
	case strings.Contains(message, "address") || strings.Contains(message, "socket"):
		return "local endpoint startup failed"
	default:
		return "startup cause unavailable"
	}
}

func productiveTaskPrivateDirectory(path string) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sid := user.User.Sid
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid.String() + "D:P(A;OICI;FA;;;" + sid.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		sid, nil, dacl, nil)
}

func productiveTaskDispatch(t *testing.T, result map[string]any, taskID, threadID string) (core.Assignment, string, string) {
	t.Helper()
	decision, _ := result["decision"].(map[string]any)
	dispatch, _ := decision["dispatch"].(map[string]any)
	// FinalizeMissionContinuation can return results loaded from its JSON record.
	var entries []struct {
		Task       string `json:"task_id"`
		Assignment string `json:"assignment_id"`
		Outbox     string `json:"outbox_id"`
		Queued     string `json:"queued_message_id"`
		Session    string `json:"session_id"`
		State      string `json:"state"`
	}
	encoded, _ := json.Marshal(dispatch["results"])
	if decision["action"] != "DISPATCH" || json.Unmarshal(encoded, &entries) != nil || len(entries) != 1 {
		t.Fatal("expected one product dispatch result")
	}
	item := entries[0]
	if item.Task != taskID || item.Session != threadID || item.Assignment == "" || item.Outbox == "" || item.Queued == "" || item.State != "SUBMITTED_UNKNOWN" {
		t.Fatalf("one queued directive acknowledgement was not confirmed (state=%q)", item.State)
	}
	return core.Assignment{ID: item.Assignment, TaskID: taskID, SessionID: threadID}, item.Outbox, item.Queued
}

func productiveTaskStoreEvidence(t *testing.T, ctx context.Context, database, project string, a core.Assignment, outbox, queued, digest string) string {
	t.Helper()
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(database), RawQuery: "mode=ro&_pragma=query_only(1)"}
	read, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	var evidenceID string
	var matches, receipts, handoffs int
	err = read.QueryRowContext(ctx, `SELECT count(*),coalesce(max(id),'') FROM evidence WHERE task_id=? AND assignment_id=? AND generation=?
		AND kind='TEST' AND assurance='CLAIM' AND outcome='PASS' AND digest=?`, a.TaskID, a.ID, a.Generation, digest).Scan(&matches, &evidenceID)
	if err != nil || matches != 1 {
		t.Fatal("missing exact bounded fixture evidence")
	}
	err = read.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE kind='DIRECTIVE_DELIVERY_OBSERVED' AND task_id=? AND assignment_id=? AND generation=?
		AND json_extract(payload,'$.project_id')=? AND json_extract(payload,'$.session_id')=? AND json_extract(payload,'$.outbox_id')=?
		AND json_extract(payload,'$.queued_message_id')=? AND json_extract(payload,'$.receipt_digest')=?`,
		a.TaskID, a.ID, a.Generation, project, a.SessionID, outbox, queued, digest).Scan(&receipts)
	if err != nil || receipts != 1 {
		t.Fatal("expected one exact cooperative receipt event")
	}
	err = read.QueryRowContext(ctx, `SELECT count(*) FROM checkpoints WHERE task_id=? AND assignment_id=? AND generation=? AND payload='lab-handoff'`,
		a.TaskID, a.ID, a.Generation).Scan(&handoffs)
	if err != nil || handoffs != 1 {
		t.Fatal("expected one exact checkpoint handoff")
	}
	return evidenceID
}

type productiveTaskItem struct {
	ID, Type, Server, Tool, Status, Text, Phase string
	Command, Cwd                                string
	AggregatedOutput                            string
	ExitCode                                    *int
	Content                                     []struct{ Type, Text string }
	Changes                                     []struct{ Path string }
}

type productiveTaskTurn struct {
	ID, Status string
	StartedAt  *int64
	Items      []productiveTaskItem
}

type productiveTaskThread struct {
	ID, CWD   string
	Ephemeral *bool
	Status    struct{ Type string }
	Turns     []productiveTaskTurn
}

type productiveTaskUsage struct {
	Total  *int64 `json:"totalTokens"`
	Input  *int64 `json:"inputTokens"`
	Output *int64 `json:"outputTokens"`
}

type productiveTaskRPCFrame struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
	Result json.RawMessage
	Error  json.RawMessage
}

type productiveTaskObserver struct {
	afterRequestSend         func()
	conn                     *websocket.Conn
	request, frames          int
	threadID, turnID         string
	grantVersion             int
	started, completed       productiveTaskTurn
	toolCompletions          map[string]int
	usage                    *productiveTaskUsage
	discovery                string
	approval                 *productiveTaskApproval
	writerArtifact           string
	reviewArtifact           string
	reviewBytes              string
	reviewReads              int
	reviewReadID             string
	reviewReadOutput         string
	budgetOnly               bool
	fileChanges              int
	classifyApprovalBoundary bool
}

type productiveTaskApproval struct {
	terminal               windows.Handle
	classificationDeadline time.Time
	pending                map[string]string
	observed               map[string]bool
	resolved               int
}

var productiveTaskAllowedTools = []string{"task_delivery_status", "task_delivery_ack", "task_checkpoint", "evidence_submit"}

func productiveTaskCatalogTools() []string {
	if os.Getenv(productiveTaskPreflight) == signedInTransportRecovery || os.Getenv(productiveTaskRecovery) == "artifact-continuation" || productiveWorktreeWriters() ||
		(os.Getenv(productiveTaskPreflight) == "" && !productiveTaskWriterEnabled()) {
		return []string{"task_delivery_status", "task_complete_native_handoff"}
	}
	return productiveTaskAllowedTools
}

var errProductiveNativeApproval = errors.New("native server requested authorization or interaction; no response was sent")
var errProductiveNativeApprovalWait = errors.New("native worker is waiting on approval or other input")

func connectProductiveTaskObserver(ctx context.Context, socket, profile string, anonymous bool) (*productiveTaskObserver, error) {
	return connectProductiveTaskObserverWithCapabilities(ctx, socket, profile, anonymous, false)
}

func connectProductiveTaskObserverWithCapabilities(ctx context.Context, socket, profile string, anonymous, experimental bool) (*productiveTaskObserver, error) {
	transport := &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 16 << 10,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return errors.New("disposable socket redirects are disabled")
	}}
	conn, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{HTTPClient: client, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, errors.New("disposable AF_UNIX observer did not connect")
	}
	conn.SetReadLimit(128 << 10)
	observer := &productiveTaskObserver{conn: conn, toolCompletions: map[string]int{}}
	var hello struct{ CodexHome string }
	err = observer.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "agent_harness_task_probe", "version": "1"},
		"capabilities": map[string]bool{"experimentalApi": experimental}}, &hello)
	if err != nil || !samePath(hello.CodexHome, profile) {
		conn.CloseNow()
		return nil, errors.New("native observer could not confirm the disposable Codex profile")
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"method":"initialized"}`)); err != nil {
		conn.CloseNow()
		return nil, errors.New("native observer initialization notification failed")
	}
	var account struct {
		Account            *struct{ Type string }
		RequiresOpenaiAuth bool
	}
	if err := observer.call(ctx, "account/read", map[string]bool{"refreshToken": false}, &account); err != nil {
		conn.CloseNow()
		return nil, errors.New("disposable runtime account type not observed")
	}
	if anonymous && (account.Account != nil || !account.RequiresOpenaiAuth) {
		conn.CloseNow()
		return nil, errors.New("disposable anonymous runtime unexpectedly reported account access")
	}
	if !anonymous && (account.Account == nil || account.Account.Type != "chatgpt") {
		conn.CloseNow()
		return nil, errors.New("disposable runtime did not report native ChatGPT account type")
	}
	return observer, nil
}

func (o *productiveTaskObserver) attach(ctx context.Context, workspace string) error {
	mode, expected := "read-only", "readOnly"
	if o.writerArtifact != "" {
		mode, expected = "workspace-write", "workspaceWrite"
	}
	var resumed struct {
		Thread                            productiveTaskThread
		ApprovalPolicy, ApprovalsReviewer string
		Sandbox                           struct {
			Type          string
			NetworkAccess bool
		}
	}
	err := o.call(ctx, "thread/resume", map[string]any{"threadId": o.threadID, "cwd": workspace, "sandbox": mode,
		"approvalPolicy": "on-request", "approvalsReviewer": "user"}, &resumed)
	if err != nil || resumed.Thread.ID != o.threadID || !samePath(resumed.Thread.CWD, workspace) || resumed.Thread.Status.Type != "idle" ||
		resumed.Thread.Ephemeral == nil || *resumed.Thread.Ephemeral || len(resumed.Thread.Turns) != 0 ||
		resumed.ApprovalPolicy != "on-request" || resumed.ApprovalsReviewer != "user" || resumed.Sandbox.Type != expected || resumed.Sandbox.NetworkAccess {
		return errors.New("native observer could not attach to the exact idle worker with its intended sandbox and on-request user approval")
	}
	return o.discover(ctx)
}

type productiveTaskCatalog struct {
	Data []struct {
		Name               string
		RuntimeStatus      string
		Tools              map[string]json.RawMessage
		ServerCapabilities json.RawMessage
		ToolsError         *string
	}
	NextCursor *string
}

func (o *productiveTaskObserver) discover(ctx context.Context) error {
	params := map[string]any{"threadId": o.threadID, "detail": "toolsAndAuthOnly", "limit": 10}
	var inventory productiveTaskCatalog
	if err := o.call(ctx, "mcpServerStatus/list", params, &inventory); err != nil || inventory.NextCursor != nil {
		return errors.New("disposable reviewer MCP inventory unavailable or truncated")
	}
	var emptyBuiltins, unexpected int
	for _, entry := range inventory.Data {
		switch {
		case entry.Name == "agent_harness":
		case entry.Name == "codex_apps" && len(entry.Tools) == 0:
			emptyBuiltins++
		default:
			unexpected++
		}
	}
	params["serverName"] = "agent_harness"
	var exact productiveTaskCatalog
	if err := o.call(ctx, "mcpServerStatus/list", params, &exact); err != nil || exact.NextCursor != nil {
		return fmt.Errorf("exact agent_harness lookup unavailable (inventory count=%d empty built-ins=%d unexpected surfaces=%d)", len(inventory.Data), emptyBuiltins, unexpected)
	}
	if len(exact.Data) != 1 || exact.Data[0].Name != "agent_harness" {
		return fmt.Errorf("exact agent_harness lookup count=%d (inventory count=%d empty built-ins=%d unexpected surfaces=%d)", len(exact.Data), len(inventory.Data), emptyBuiltins, unexpected)
	}
	entry := exact.Data[0]
	startup := "unknown"
	switch entry.RuntimeStatus {
	case "notStarted", "starting", "connected", "authenticationRequired", "failed", "cancelled", "disabled":
		startup = entry.RuntimeStatus
	}
	initialized := len(entry.ServerCapabilities) != 0 && string(entry.ServerCapabilities) != "null"
	o.discovery = fmt.Sprintf("server=agent_harness startup=%s initialized=%t catalogError=%t tools=%d inventory=%d empty built-ins=%d unexpected surfaces=%d",
		startup, initialized, entry.ToolsError != nil, len(entry.Tools), len(inventory.Data), emptyBuiltins, unexpected)
	allowedTools := productiveTaskCatalogTools()
	if unexpected != 0 || !initialized || entry.ToolsError != nil || len(entry.Tools) != len(allowedTools) {
		return fmt.Errorf("authorized Harness catalog unavailable (%s)", o.discovery)
	}
	for _, tool := range allowedTools {
		if _, ok := entry.Tools[tool]; !ok {
			return fmt.Errorf("the generated Harness MCP server did not expose %s (%s)", tool, o.discovery)
		}
	}
	return nil
}

func (o *productiveTaskObserver) call(ctx context.Context, method string, params any, target any) error {
	frame, err := o.requestFrame(ctx, method, params)
	if err != nil {
		return err
	}
	if frame.Error != nil || frame.Result == nil || json.Unmarshal(frame.Result, target) != nil {
		return fmt.Errorf("native %s exact response unconfirmed", method)
	}
	return nil
}

func (o *productiveTaskObserver) requestFrame(ctx context.Context, method string, params any) (productiveTaskRPCFrame, error) {
	o.request++
	data, err := json.Marshal(map[string]any{"id": o.request, "method": method, "params": params})
	if err != nil {
		return productiveTaskRPCFrame{}, err
	}
	if err := o.conn.Write(ctx, websocket.MessageText, data); err != nil {
		return productiveTaskRPCFrame{}, fmt.Errorf("native %s send unconfirmed", method)
	}
	if o.afterRequestSend != nil {
		o.afterRequestSend()
	}
	for {
		frame, err := o.receive(ctx)
		if err != nil {
			return frame, err
		}
		if frame.Method != "" {
			continue
		}
		if string(frame.ID) != strconv.Itoa(o.request) {
			return productiveTaskRPCFrame{}, fmt.Errorf("native %s exact response unconfirmed", method)
		}
		return frame, nil
	}
}

func (o *productiveTaskObserver) receive(ctx context.Context) (productiveTaskRPCFrame, error) {
	if o.frames >= 512 {
		return productiveTaskRPCFrame{}, errors.New("native observer frame limit reached")
	}
	readCtx := ctx
	if o.approval != nil && !o.approval.classificationDeadline.IsZero() {
		var cancel context.CancelFunc
		readCtx, cancel = context.WithDeadline(ctx, o.approval.classificationDeadline)
		defer cancel()
	}
	kind, data, err := o.conn.Read(readCtx)
	var frame productiveTaskRPCFrame
	if err != nil || kind != websocket.MessageText || json.Unmarshal(data, &frame) != nil {
		if o.approval != nil && !o.approval.classificationDeadline.IsZero() && readCtx.Err() != nil {
			return frame, errors.New("native approval wait lacked matching authorized Harness metadata within four seconds")
		}
		return frame, errors.New("bounded native observer read failed")
	}
	o.frames++
	if frame.Method != "" && frame.ID != nil {
		if o.approval == nil {
			return frame, errProductiveNativeApproval
		}
		return frame, o.observeProductiveApproval(frame)
	}
	switch frame.Method {
	case "thread/status/changed", "turn/started", "turn/completed", "item/started", "item/completed", "item/commandExecution/outputDelta", "thread/tokenUsage/updated", "serverRequest/resolved":
	case "item/autoApprovalReview/started", "item/autoApprovalReview/completed":
		if o.approval != nil || o.classifyApprovalBoundary || o.writerArtifact != "" || o.reviewArtifact != "" || o.budgetOnly {
			return frame, errors.New("native trial observed unexpected automatic approval activity")
		}
		return frame, nil
	default:
		return frame, nil
	}
	var event struct {
		ThreadID, TurnID string
		ItemID, Delta    string
		RequestID        json.RawMessage
		Turn             productiveTaskTurn
		Item             productiveTaskItem
		Status           struct{ ActiveFlags []string }
		TokenUsage       struct{ Total *productiveTaskUsage }
	}
	if json.Unmarshal(frame.Params, &event) != nil {
		return frame, errors.New("native notification metadata invalid")
	}
	if frame.Method == "thread/status/changed" {
		if !o.classifyApprovalBoundary && event.ThreadID == o.threadID && len(event.Status.ActiveFlags) != 0 {
			return frame, o.observeProductiveApprovalWait(event.Status.ActiveFlags)
		}
		return frame, nil
	}
	if frame.Method == "serverRequest/resolved" {
		if o.approval != nil && event.ThreadID == o.threadID {
			if tool, ok := o.approval.pending[string(event.RequestID)]; ok {
				delete(o.approval.pending, string(event.RequestID))
				o.approval.resolved++
				fmt.Printf("HARNESS_MCP_APPROVAL_CLOSED tool=%s reviewer=%s\n", tool, o.threadID)
			}
		}
		return frame, nil
	}
	turn := event.TurnID
	if event.Turn.ID != "" {
		turn = event.Turn.ID
	}
	if event.ThreadID != o.threadID || !nativequeue.ValidThreadID(turn) || (o.turnID != "" && o.turnID != turn) {
		return frame, errors.New("native notification observed a foreign or additional thread or turn")
	}
	o.turnID = turn
	switch frame.Method {
	case "turn/started":
		if o.started.ID != "" {
			return frame, errors.New("native observer saw an additional turn start")
		}
		o.started = event.Turn
	case "turn/completed":
		if o.completed.ID != "" {
			return frame, errors.New("native observer saw an additional turn completion")
		}
		o.completed = event.Turn
	case "item/commandExecution/outputDelta":
		if o.reviewArtifact != "" {
			if o.reviewReadID == "" || o.reviewReadID != event.ItemID || len(o.reviewReadOutput)+len(event.Delta) > 4096 {
				return frame, errors.New("native reviewer read output scope or size was unconfirmed")
			}
			o.reviewReadOutput += event.Delta
		}
	case "item/started", "item/completed":
		if o.reviewArtifact != "" && event.Item.Type == "commandExecution" {
			if !samePath(event.Item.Cwd, filepath.Dir(o.reviewArtifact)) || !exactFixtureReadCommand(event.Item.Command, filepath.Base(o.reviewArtifact)) || o.reviewReads != 0 {
				return frame, errors.New("native reviewer did not use the exact fixture read")
			}
			if frame.Method == "item/started" {
				if event.Item.ID == "" || o.reviewReadID != "" {
					return frame, errors.New("native reviewer started an additional or unbound read")
				}
				o.reviewReadID = event.Item.ID
				return frame, nil
			}
			output := event.Item.AggregatedOutput
			if output == "" {
				output = o.reviewReadOutput
			}
			if o.reviewReadID == "" || o.reviewReadID != event.Item.ID || event.Item.Status != "completed" || event.Item.ExitCode == nil || *event.Item.ExitCode != 0 ||
				!matchesFixtureReadOutput(output, o.reviewBytes) {
				return frame, fmt.Errorf("native review read did not confirm the fixture line: status=%q exit-zero=%t output-bytes=%d", event.Item.Status,
					event.Item.ExitCode != nil && *event.Item.ExitCode == 0, len(output))
			}
			o.reviewReads++
			return frame, nil
		}
		if o.budgetOnly && event.Item.Type != "userMessage" && event.Item.Type != "agentMessage" && event.Item.Type != "reasoning" {
			return frame, errors.New("native budget trial observed an unexpected execution item")
		}
		if o.writerArtifact != "" && event.Item.Type == "fileChange" {
			if frame.Method == "item/completed" {
				if event.Item.Status != "completed" || len(event.Item.Changes) != 1 ||
					(!samePath(event.Item.Changes[0].Path, o.writerArtifact) && event.Item.Changes[0].Path != filepath.Base(o.writerArtifact)) ||
					o.fileChanges != 0 {
					return frame, errors.New("native writer did not complete exactly the assigned file change")
				}
				o.fileChanges++
			}
			return frame, nil
		}
		if !productiveTaskAllowedItem(event.Item) {
			return frame, errors.New("native observer saw a tool or item outside the authorized Harness task")
		}
		if frame.Method == "item/completed" && event.Item.Type == "mcpToolCall" {
			if event.Item.Status != "completed" {
				return frame, fmt.Errorf("authorized Harness tool %s did not complete successfully", event.Item.Tool)
			}
			o.toolCompletions[event.Item.Tool]++
		}
	case "thread/tokenUsage/updated":
		usage := event.TokenUsage.Total
		if usage != nil && usage.Total != nil && *usage.Total > 0 && usage.Input != nil && *usage.Input >= 0 && usage.Output != nil && *usage.Output >= 0 {
			o.usage = usage
		}
	}
	return frame, nil
}

func (o *productiveTaskObserver) observeProductiveApprovalWait(flags []string) error {
	if o.approval == nil {
		return errProductiveNativeApprovalWait
	}
	for _, flag := range flags {
		if flag != "waitingOnApproval" && flag != "waitingOnUserInput" {
			return errors.New("native reviewer reported an unclassified wait")
		}
	}
	if state, err := windows.WaitForSingleObject(o.approval.terminal, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return errors.New("native TUI exited while reviewer approval was pending")
	}
	if len(o.approval.pending) == 0 && o.approval.classificationDeadline.IsZero() {
		o.approval.classificationDeadline = time.Now().Add(4 * time.Second)
		fmt.Printf("HARNESS_MCP_WAIT_CLASSIFYING reviewer=%s\n", o.threadID)
	}
	return nil
}

func (o *productiveTaskObserver) observeProductiveApproval(frame productiveTaskRPCFrame) error {
	turn, tool, err := o.productiveApprovalRequest(frame)
	if err != nil {
		return err
	}
	if state, err := windows.WaitForSingleObject(o.approval.terminal, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return errors.New("native approval trial had no live official TUI to accept operator input")
	}
	if o.approval.observed[tool] || len(o.approval.pending) != 0 {
		return errors.New("native approval trial observed repeated or overlapping tool approval requests")
	}
	o.turnID = turn
	o.approval.observed[tool] = true
	o.approval.pending[string(frame.ID)] = tool
	o.approval.classificationDeadline = time.Time{}
	fmt.Printf("HARNESS_MCP_APPROVAL_REQUIRED tool=%s reviewer=%s turn=%s action=operator-allow-once-in-native-TUI\n", tool, o.threadID, o.turnID)
	return nil
}

func (o *productiveTaskObserver) productiveApprovalRequest(frame productiveTaskRPCFrame) (string, string, error) {
	if frame.Method != "mcpServer/elicitation/request" {
		return "", "", errors.New("native trial received a request outside scoped Harness MCP approval; no response was sent")
	}
	var request struct {
		ThreadID, TurnID, ServerName, Mode string
		Meta                               struct {
			Kind string `json:"codex_approval_kind"`
			Tool string `json:"tool_name"`
		} `json:"_meta"`
	}
	if json.Unmarshal(frame.Params, &request) != nil || request.ThreadID != o.threadID ||
		!nativequeue.ValidThreadID(request.TurnID) || (o.turnID != "" && o.turnID != request.TurnID) ||
		request.ServerName != "agent_harness" || request.Mode != "form" || request.Meta.Kind != "mcp_tool_call" {
		return "", "", errors.New("native elicitation did not identify an authorized Harness tool approval; no response was sent")
	}
	tool := strings.TrimPrefix(request.Meta.Tool, "mcp__agent_harness__")
	if !productiveTaskAllowedItem(productiveTaskItem{Type: "mcpToolCall", Server: request.ServerName, Tool: tool}) {
		return "", "", errors.New("native approval was for a tool outside the authorized Harness operations")
	}
	return request.TurnID, tool, nil
}

func productiveTaskAllowedItem(item productiveTaskItem) bool {
	switch item.Type {
	case "userMessage", "agentMessage", "reasoning":
		return true
	case "mcpToolCall":
		if item.Server == "agent_harness" {
			for _, tool := range productiveTaskCatalogTools() {
				if item.Tool == tool {
					return true
				}
			}
		}
	}
	return false
}

func (o *productiveTaskObserver) readback(ctx context.Context, workspace, project string, assignment core.Assignment, outbox string) error {
	var response struct{ Thread productiveTaskThread }
	err := o.call(ctx, "thread/read", map[string]any{"threadId": o.threadID, "includeTurns": true}, &response)
	thread := response.Thread
	if err != nil || thread.ID != o.threadID || !samePath(thread.CWD, workspace) || thread.Ephemeral == nil || *thread.Ephemeral ||
		len(thread.Turns) != 1 || thread.Turns[0].ID != o.completed.ID || thread.Turns[0].Status != "completed" {
		return errors.New("native history did not confirm exactly one completed turn for the persistent reviewer")
	}
	for _, tool := range productiveTaskCatalogTools() {
		if o.toolCompletions[tool] != 1 {
			return fmt.Errorf("native notifications did not confirm exactly one completed %s", tool)
		}
	}
	directive := fmt.Sprintf("AGENT-HARNESS v1;kind=TASK_DIRECTIVE;project=%s;task=%s;assignment=%s;generation=%d;session=%s;outbox=%s;objective=",
		project, assignment.TaskID, assignment.ID, assignment.Generation, assignment.SessionID, outbox)
	var directives, finals int
	sentinelMatched := false
	for _, item := range thread.Turns[0].Items {
		if !productiveTaskAllowedItem(item) {
			return errors.New("native history included activity outside the permitted Harness task")
		}
		if item.Type == "userMessage" {
			if len(item.Content) != 1 || item.Content[0].Type != "text" || !strings.HasPrefix(item.Content[0].Text, directive) {
				return errors.New("native user message was not the exact scoped Harness directive")
			}
			directives++
		}
		if item.Type == "agentMessage" && item.Phase == "final_answer" {
			sentinelMatched = strings.TrimSpace(item.Text) == productiveTaskSentinel
			finals++
		}
	}
	if directives != 1 || finals != 1 {
		return errors.New("native history did not contain exactly one directive and final response")
	}
	fmt.Printf("HARNESS_MCP_FINAL_TEXT_SENTINEL_MATCHED=%t\n", sentinelMatched)
	var goal struct {
		Goal struct{ ThreadID, Status string }
	}
	if err := o.call(ctx, "thread/goal/get", map[string]string{"threadId": o.threadID}, &goal); err != nil || goal.Goal.ThreadID != o.threadID || goal.Goal.Status != "paused" {
		return errors.New("native Goal readback did not remain paused after the exact worker turn")
	}
	return nil
}

func TestProductiveDirectFreshWriterSelection(t *testing.T) {
	for _, mode := range []string{productiveFreshWriter, productiveFreshHandoff, productiveFreshDelivery, productiveFreshOpenEnded} {
		if !productiveDirectFreshWriter(mode, "direct") || productiveDirectFreshWriter(mode, "") ||
			productiveDirectFreshWriter(mode, "1") {
			t.Fatalf("unexpected direct approval selection for %s", mode)
		}
	}
	for _, mode := range []string{"", "interrupt", productiveReviewSuccessor, freshOpenEndedIntegration, freshOpenEndedRepair} {
		if productiveDirectFreshWriter(mode, "direct") {
			t.Fatalf("direct writer approval selected an unrelated probe: %q", mode)
		}
	}
}

func TestProductiveHeadlessHandoffSelection(t *testing.T) {
	if !productiveHeadlessHandoff(productiveFreshHandoff, "") {
		t.Fatal("the fresh handoff selector with no approval client must enable headless verification")
	}
	for _, mode := range []string{"", productiveFreshWriter, productiveFreshHandoff, productiveFreshDelivery, productiveFreshOpenEnded} {
		for _, approval := range []string{"", "1", "direct"} {
			if (mode != productiveFreshHandoff || approval != "") && productiveHeadlessHandoff(mode, approval) {
				t.Fatalf("headless verification selected a different probe or an approval client: %q, %q", mode, approval)
			}
		}
	}
}
