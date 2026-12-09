package main

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"os"

	"agent-harness/internal/activation"
	"agent-harness/internal/mcp"
	"agent-harness/internal/store"
)

func runCoordinator() error {
	if len(os.Args) < 3 {
		return errors.New("usage: agent-harness coordinator status|enable|revoke --project-root <path>")
	}
	operation := os.Args[2]
	if operation != "status" && operation != "enable" && operation != "revoke" {
		return errors.New("unsupported coordinator operation")
	}
	f := flag.NewFlagSet("coordinator "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "already bootstrapped and enrolled project root")
	expected := f.Int("expected-version", -1, "current grant version, zero for first setup")
	mission := f.String("mission", "", "one existing mission to delegate")
	ceiling := f.Int("max-concurrency", 0, "maximum assignments the coordinator can authorize, 1 through 4")
	dispatchCodex := f.String("dispatch-codex", "", "explicitly delegate native dispatch via this approved absolute Codex executable")
	confirm := f.Bool("confirm", false, "explicitly authorize this delegation change")
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if operation != "status" && (!*confirm || *expected < 0 || *expected == math.MaxInt) {
		return errors.New("grant changes require --confirm and a current --expected-version")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	open := store.Open
	if operation == "status" {
		open = store.OpenReadOnly
	}
	db, err := open(binding.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	project := binding.Manifest.ProjectID
	current, err := db.CoordinatorGrant(project)
	if err != nil {
		return err
	}
	var workspace string
	switch operation {
	case "enable":
		if *expected != current.Version {
			return errors.New("coordinator grant version changed")
		}
		if *mission == "" || *ceiling < 1 || *ceiling > 4 {
			return errors.New("enable requires --mission and --max-concurrency from 1 through 4")
		}
		session, err := binding.ApprovedSession()
		if err != nil {
			return err
		}
		if *dispatchCodex != "" && (binding.Manifest.DispatchMode != "ACTIVE" || !binding.Manifest.CanaryVerified ||
			!binding.Manifest.TaskCanaryVerified || binding.Manifest.NativeDelivery != "PASS" || binding.Manifest.Scheduler != "PASS") {
			return errors.New("native dispatch delegation requires verified ACTIVE activation and both canaries")
		}
		workspace, err = binding.PrepareWorkspace(current.Version + 1)
		if err != nil {
			return err
		}
		var grant store.CoordinatorGrant
		if *dispatchCodex == "" {
			grant, err = db.IssueCoordinatorGrant(project, *mission, session, *expected, *ceiling)
		} else {
			grant, err = db.IssueCoordinatorDispatchGrant(project, *mission, session, *expected, *ceiling, *dispatchCodex)
		}
		if err != nil {
			return err
		}
		current = grant
	case "revoke":
		current, err = db.RevokeCoordinatorGrant(project, *expected)
	case "status":
		if current.Active {
			workspace = binding.Workspace(current.Version)
		}
	}
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "grant": current, "coordinator_workspace": workspace}))
	return nil
}

func openCoordinatorMCP(root string, version int) (*mcp.Server, error) {
	if version < 1 {
		return nil, errors.New("coordinator MCP requires a positive grant version")
	}
	binding, err := activation.BindCoordinator(root)
	if err != nil {
		return nil, err
	}
	if err := binding.CheckWorkspace(version); err != nil {
		return nil, err
	}
	session, err := binding.ApprovedSession()
	if err != nil {
		return nil, err
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return nil, err
	}
	grant, err := db.CoordinatorGrant(binding.Manifest.ProjectID)
	if err == nil && (grant.Version != version || grant.SessionID != session) {
		err = errors.New("coordinator MCP grant does not match its launch configuration")
	}
	if err == nil {
		err = db.ValidateCoordinatorGrant(grant)
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	server := &mcp.Server{Store: db, Project: grant.ProjectID, Coordinator: &grant}
	if grant.CodexExecutable != "" {
		server.DispatchMission = func(requestID string) (map[string]any, error) {
			current, err := activation.BindCoordinator(root)
			if err != nil {
				return nil, err
			}
			if current.Database != binding.Database {
				return nil, errors.New("coordinator database binding changed")
			}
			return activation.ContinueDelegatedMission(current.Manifest, grant, requestID)
		}
	}
	return server, nil
}
