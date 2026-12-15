//go:build windows

package activation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// These fixtures can change the managed worker grant before its readback.
func conflictingProductiveHeadlessFixture() string {
	for _, selector := range []string{
		"AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE",
		"AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE",
		"AGENT_HARNESS_MXC_RETIREMENT_PROBE",
		"AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE",
		"AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE",
	} {
		if os.Getenv(selector) != "" {
			return selector
		}
	}
	return ""
}

type productiveMCPToolPolicy struct {
	ApprovalMode string `json:"approval_mode"`
}

type productiveMCPServerPolicy struct {
	Command         string                             `json:"command"`
	Args            []string                           `json:"args"`
	CWD             string                             `json:"cwd"`
	Enabled         *bool                              `json:"enabled"`
	EnabledTools    []string                           `json:"enabled_tools"`
	DisabledTools   []string                           `json:"disabled_tools"`
	DefaultApproval string                             `json:"default_tools_approval_mode"`
	Tools           map[string]productiveMCPToolPolicy `json:"tools"`
}

func productiveClaimMCPArgs(project, database string) []string {
	return []string{"mcp", "--project", project, "--db", database}
}

func checkProductiveHeadlessClaimPolicy(ctx context.Context, observer *productiveTaskObserver, workspace, executable string, args []string) error {
	var readback struct {
		Config struct {
			Servers map[string]productiveMCPServerPolicy `json:"mcp_servers"`
		}
	}
	if err := observer.call(ctx, "config/read", map[string]any{"cwd": workspace, "includeLayers": false}, &readback); err != nil {
		return errors.New("headless handoff requires confirmed effective Codex tool configuration")
	}
	return validateProductiveHeadlessClaimPolicy(readback.Config.Servers, executable, args)
}

func validateProductiveHeadlessClaimPolicy(servers map[string]productiveMCPServerPolicy, executable string, args []string) error {
	enabled := func(server productiveMCPServerPolicy) bool { return server.Enabled == nil || *server.Enabled }
	worker, found := servers["agent_harness"]
	if !found || !enabled(worker) || !samePath(worker.Command, executable) ||
		!samePath(worker.CWD, filepath.Dir(executable)) || !slices.Equal(worker.Args, args) {
		return errors.New("headless handoff requires the exact disposable Harness MCP command and project binding")
	}
	for name, server := range servers {
		if name != "agent_harness" && enabled(server) {
			return errors.New("headless handoff requires an isolated worker MCP catalog")
		}
	}
	const readTool = "task_delivery_status"
	if len(worker.EnabledTools) != 2 || !slices.Contains(worker.EnabledTools, readTool) ||
		!slices.Contains(worker.EnabledTools, productiveFreshHandoffTool) ||
		slices.Contains(worker.DisabledTools, readTool) || slices.Contains(worker.DisabledTools, productiveFreshHandoffTool) {
		return errors.New("headless handoff requires only the worker delivery read and claim tools")
	}
	switch worker.DefaultApproval {
	case "", "auto", "prompt", "writes":
	default:
		return errors.New("headless handoff rejects broad worker MCP preauthorization")
	}
	if worker.Tools[productiveFreshHandoffTool].ApprovalMode != "approve" {
		return errors.New("headless handoff requires prior authorization for the exact worker claim tool")
	}
	for name, policy := range worker.Tools {
		if name != productiveFreshHandoffTool && policy.ApprovalMode == "approve" {
			return errors.New("headless handoff requires the claim tool to be the only preauthorized MCP tool")
		}
	}
	readApproval := worker.Tools[readTool].ApprovalMode
	if readApproval == "" {
		readApproval = worker.DefaultApproval
	}
	if readApproval == "prompt" {
		return errors.New("headless handoff cannot require a prompt for the read-only delivery lookup")
	}
	return nil
}

func TestProductiveHeadlessClaimPolicy(t *testing.T) {
	executable := filepath.Join(t.TempDir(), "agent-harness.exe")
	args := productiveClaimMCPArgs("disposable", "fixture.db")
	for _, tc := range []struct {
		name   string
		change func(map[string]productiveMCPServerPolicy, *productiveMCPServerPolicy)
		wantOK bool
	}{
		{name: "exact claim only", wantOK: true},
		{name: "missing claim approval", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			delete(worker.Tools, productiveFreshHandoffTool)
		}},
		{name: "blanket approval", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.DefaultApproval = "approve"
		}},
		{name: "inherited delivery lookup prompt", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.DefaultApproval = "prompt"
		}},
		{name: "explicit delivery lookup prompt", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.DefaultApproval = "writes"
			worker.Tools["task_delivery_status"] = productiveMCPToolPolicy{ApprovalMode: "prompt"}
		}},
		{name: "delivery lookup uses read-only behavior", wantOK: true, change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.DefaultApproval = "prompt"
			worker.Tools["task_delivery_status"] = productiveMCPToolPolicy{ApprovalMode: "writes"}
		}},
		{name: "extra tool approval", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.Tools["acceptance_evaluate"] = productiveMCPToolPolicy{ApprovalMode: "approve"}
		}},
		{name: "claim disabled", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.DisabledTools = []string{productiveFreshHandoffTool}
		}},
		{name: "foreign project", change: func(_ map[string]productiveMCPServerPolicy, worker *productiveMCPServerPolicy) {
			worker.Args = []string{"mcp", "--project", "foreign", "--db", "fixture.db"}
		}},
		{name: "additional MCP server", change: func(servers map[string]productiveMCPServerPolicy, _ *productiveMCPServerPolicy) {
			servers["other"] = productiveMCPServerPolicy{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := productiveMCPServerPolicy{
				Command: executable, Args: args, CWD: filepath.Dir(executable),
				EnabledTools: []string{"task_delivery_status", productiveFreshHandoffTool},
				Tools:        map[string]productiveMCPToolPolicy{productiveFreshHandoffTool: {ApprovalMode: "approve"}},
			}
			servers := make(map[string]productiveMCPServerPolicy)
			if tc.change != nil {
				tc.change(servers, &worker)
			}
			servers["agent_harness"] = worker
			err := validateProductiveHeadlessClaimPolicy(servers, executable, args)
			if (err == nil) != tc.wantOK {
				t.Fatalf("headless policy validation returned %v", err)
			}
		})
	}
}

func TestProductiveHeadlessRejectsConflictingFixtureSelectors(t *testing.T) {
	for _, selector := range []string{
		"AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE",
		"AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE",
		"AGENT_HARNESS_MXC_RETIREMENT_PROBE",
		"AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE",
		"AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE",
	} {
		t.Setenv(selector, "")
	}
	if got := conflictingProductiveHeadlessFixture(); got != "" {
		t.Fatalf("isolated probe reported conflicting selector %s", got)
	}
	for _, tc := range []struct {
		key, value string
	}{
		{"AGENT_HARNESS_INTEGRATION_CONTINUATION_PROBE", "mixed"},
		{"AGENT_HARNESS_MXC_CAPACITY_CONTINUATION_PROBE", "provision-budget"},
		{"AGENT_HARNESS_MXC_RETIREMENT_PROBE", "1"},
		{"AGENT_HARNESS_SCRATCH_WORKSPACE_PROBE", "1"},
		{"AGENT_HARNESS_ARTIFACT_DIRECTORY_PROBE", "1"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if got := conflictingProductiveHeadlessFixture(); got != tc.key {
				t.Fatalf("expected conflicting selector %s, got %s", tc.key, got)
			}
		})
	}
}

func TestProductiveAnonymousClaimHandoffSelection(t *testing.T) {
	for _, tc := range []struct {
		preflight, recovery, mode string
		want                      bool
	}{
		{"anonymous", "workspace-writers", "handoff", true},
		{"signed-in", "workspace-writers", "handoff", false},
		{"anonymous", "", "handoff", false},
		{"anonymous", "workspace-writers", "replacement-handoff", false},
		{"anonymous-tui", "workspace-writers", "handoff", false},
	} {
		if got := productiveAnonymousClaimHandoff(tc.preflight, tc.recovery, tc.mode); got != tc.want {
			t.Fatalf("claim handoff selection for %q, %q, %q = %t, want %t", tc.preflight, tc.recovery, tc.mode, got, tc.want)
		}
	}
}
