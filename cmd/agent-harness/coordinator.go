package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/mcp"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func runCoordinator() error {
	if len(os.Args) < 3 {
		return errors.New("usage: agent-harness coordinator status|enable|revoke|approval-panel|project-read-membership|authorize-rotation --project-root <path>")
	}
	operation := os.Args[2]
	if operation == "project-read-membership" || operation == "authorize-rotation" {
		return runCoordinatorProjectReadMembershipOperation(operation, os.Args[3:])
	}
	if operation != "status" && operation != "enable" && operation != "revoke" && operation != "approval-panel" {
		return errors.New("unsupported coordinator operation")
	}
	f := flag.NewFlagSet("coordinator "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "already bootstrapped and enrolled project root")
	stableWorkspace := f.Bool("stable-workspace", false, "prepare a Desktop workspace that follows approved grants for this enrollment")
	expected := f.Int("expected-version", -1, "current grant version, zero for first setup")
	mission := f.String("mission", "", "existing mission, omit to authorize one new objective")
	ceiling := f.Int("max-concurrency", 0, "maximum assignments the coordinator can authorize, 1 through 4")
	provisionAttempts := f.Int("max-provision-attempts", 0, "managed native worker allocation attempts per grant, defaults to 4")
	dispatchCodex := f.String("dispatch-codex", "", "explicitly delegate native dispatch via this approved absolute Codex executable")
	workerSocket := f.String("worker-socket", "", "explicitly authorize read-only reviewer provisioning via this local runtime socket")
	writableProfile := f.String("writable-worker-profile", "", "delegate one MXC implementation worker using this private Codex profile")
	snapshotProfile := f.String("snapshot-reviewer-profile", "", "delegate exact revision snapshot reviewers in this private Codex profile")
	workspaceWriters := f.Bool("workspace-writers", false, "delegate isolated managed worktree writers instead of a primary checkout writer")
	workspacePool := f.String("workspace-pool", "", "delegate worktree preparation in this approved existing pool")
	workspaceBase := f.String("workspace-base", "", "pin the exact commit for delegated worktree preparation")
	recoverWriterProfile := f.String("recover-writer-profile", "", "reconcile an existing writer archive using this private profile, without native dispatch")
	amendObjective := f.Bool("allow-objective-amendment", false, "explicitly authorize objective amendments in the selected existing mission")
	interruptReviewer := f.Bool("allow-reviewer-interruption", false, "explicitly delegate interruption of exact in-progress turns for reviewers provisioned under this private runtime grant")
	interruptWriter := f.Bool("allow-writer-interruption", false, "delegate exact-turn interruption of the bound writable worker")
	pauseManagedGoal := f.Bool("allow-managed-goal-pause", false, "delegate status-only Goal pause for assigned managed worktree writers")
	retireManaged := f.Bool("allow-managed-writer-retirement", false, "delegate archive of accepted managed writers with settled delivery in a private runtime under exclusive Harness control")
	cleanupWorkspaces := f.Bool("allow-workspace-cleanup", false, "delegate preserved-worktree removal under exclusive Harness custody")
	cleanupSnapshots := f.Bool("allow-snapshot-cleanup", false, "also delegate accepted and archived review snapshot removal under exclusive Harness custody")
	scratch := f.Bool("allow-scratch-workspace", false, "delegate scratch directory preparation in the approved workspace pool")
	artifacts := f.Bool("allow-artifact-workspace", false, "delegate artifact directory work in the approved workspace pool")
	cleanupUnusedWorktrees := f.Bool("allow-unused-worktree-cleanup", false, "delegate removal of unused worktrees from the pinned preparation pool under exclusive Harness custody")
	captureWorkspaces := f.Bool("allow-workspace-capture", false, "delegate capture of approved managed writer handoffs under exclusive private runtime custody")
	artifactGit := f.String("artifact-git", "", "delegate committed-artifact verification using this approved absolute Git executable")
	teamArtifacts := f.Bool("allow-team-artifact-admission", false, "delegate admission of pinned committed-artifact policies for team workflow stages")
	openEndedGit := f.Bool("allow-open-ended-git", false, "delegate ADR-020 scope admission in a disposable project")
	integrationTarget := f.String("integration-target", "", "delegate candidate preparation for this exact dedicated Harness local branch using --artifact-git")
	integrationAccept := f.Bool("allow-integration-acceptance", false, "delegate task acceptance from an exact operator-promoted integration revision")
	integrationRecipePath := f.String("integration-recipe", "", "delegate the exact locally approved JSON verification recipe")
	integrationRecipeCustody := f.Bool("confirm-integration-snapshot-custody", false, "confirm exclusive Harness custody of the recipe snapshot parent while the grant is active")
	confirm := f.Bool("confirm", false, "explicitly authorize this delegation change")
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if *stableWorkspace && operation != "enable" {
		return errors.New("--stable-workspace requires coordinator enable")
	}
	if operation != "status" && (!*confirm || *expected < 0 || *expected == math.MaxInt) {
		return errors.New("grant changes require --confirm and a current --expected-version")
	}
	if (*integrationRecipePath != "" || *integrationRecipeCustody) && operation != "enable" {
		return errors.New("integration recipe delegation requires coordinator enable")
	}
	var provisionBudgetSpecified bool
	f.Visit(func(arg *flag.Flag) {
		provisionBudgetSpecified = provisionBudgetSpecified || arg.Name == "max-provision-attempts"
	})
	if provisionBudgetSpecified && (operation != "enable" || !*workspaceWriters || *provisionAttempts < 1 || *provisionAttempts > store.MaxNativeWorkerProvisionAttempts) {
		return fmt.Errorf("--max-provision-attempts requires coordinator enable with --workspace-writers and 1 through %d attempts", store.MaxNativeWorkerProvisionAttempts)
	}
	if *snapshotProfile != "" && (operation != "enable" || *mission == "" || *workerSocket == "" || *dispatchCodex == "" ||
		*artifactGit == "" || *recoverWriterProfile != "" || (*cleanupWorkspaces && !*workspaceWriters) ||
		(*writableProfile != "" && *writableProfile != *snapshotProfile)) {
		return errors.New("snapshot reviewer delegation requires an existing mission, private worker runtime, dispatch and approved Git")
	}
	if *openEndedGit && (operation != "enable" || !*teamArtifacts || !*captureWorkspaces || !*workspaceWriters ||
		*writableProfile == "" || *snapshotProfile == "" || *workspaceBase == "") {
		return errors.New("open-ended Git requires explicit artifact admission, managed capture, approved base and fresh writers and reviewers")
	}
	if *openEndedGit && *integrationAccept && *integrationRecipePath == "" {
		return errors.New("open-ended Git integration acceptance requires a pinned --integration-recipe before enabling the grant")
	}
	if *teamArtifacts && (operation != "enable" || *mission == "" || *artifactGit == "" || *recoverWriterProfile != "" ||
		(*cleanupWorkspaces && !*workspaceWriters)) {
		return errors.New("team artifact admission requires coordinator enable with an initialized mission and --artifact-git")
	}
	if (*workspacePool != "" || *workspaceBase != "") && (operation != "enable" || !*workspaceWriters || *workspacePool == "" || *workspaceBase == "") {
		return errors.New("workspace preparation requires coordinator enable with --workspace-writers, --workspace-pool, and --workspace-base")
	}
	if *cleanupUnusedWorktrees && (operation != "enable" || !*cleanupWorkspaces || *workspacePool == "") {
		return errors.New("unused worktree cleanup requires coordinator enable with --allow-workspace-cleanup, --workspace-pool and --workspace-base")
	}
	if (*scratch || *artifacts) && (operation != "enable" || *workspacePool == "") {
		return errors.New("directory workspace delegation requires coordinator enable with an approved workspace pool")
	}
	if *cleanupSnapshots && (operation != "enable" || !*cleanupWorkspaces || *mission == "" ||
		(*workspaceWriters && (*workspacePool == "" || *snapshotProfile == ""))) {
		return errors.New("snapshot cleanup requires explicit workspace cleanup and an initialized mission with approved custody")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	open := store.Open
	if operation == "status" || operation == "approval-panel" {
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
		if *openEndedGit && binding.Manifest.Profile != "disposable" {
			return errors.New("open-ended Git is restricted to disposable projects")
		}
		if *expected != current.Version {
			return errors.New("coordinator grant version changed")
		}
		if *ceiling < 1 || *ceiling > 4 {
			return errors.New("enable requires --max-concurrency from 1 through 4")
		}
		session, err := binding.ApprovedSession()
		if err != nil {
			return err
		}
		if *dispatchCodex != "" && (*mission == "" || binding.Manifest.DispatchMode != "ACTIVE" || !binding.Manifest.CanaryVerified ||
			!binding.Manifest.TaskCanaryVerified || binding.Manifest.NativeDelivery != "PASS" || binding.Manifest.Scheduler != "PASS") {
			return errors.New("native dispatch delegation requires verified ACTIVE activation and both canaries")
		}
		if *workerSocket != "" && *mission == "" {
			return errors.New("native reviewer provisioning requires an initialized mission")
		}
		if *amendObjective && *mission == "" {
			return errors.New("objective amendment requires an initialized mission")
		}
		if *artifactGit != "" && *mission == "" {
			return errors.New("committed artifact verification requires an initialized mission")
		}
		if *integrationTarget != "" && (!store.IsIntegrationPreparationRef(*integrationTarget) || *mission == "" || *artifactGit == "" ||
			*recoverWriterProfile != "" || (*cleanupWorkspaces && !*workspaceWriters)) {
			return errors.New("integration preparation requires an open mission, approved artifact Git and an exact dedicated Harness local branch")
		}
		if *integrationAccept && *integrationTarget == "" {
			return errors.New("integration acceptance delegation requires an exact integration target")
		}
		var recipeDigest string
		if *integrationRecipePath != "" || *integrationRecipeCustody {
			if *integrationRecipePath == "" || *integrationTarget == "" || !*integrationRecipeCustody {
				return errors.New("integration recipe delegation requires a target, an approved recipe file and snapshot custody confirmation")
			}
			var recipe integrationRecipe
			recipe, _, recipeDigest, err = loadDelegatedIntegrationRecipe(binding.Manifest, *integrationRecipePath)
			if err != nil {
				return err
			}
			if err := withIntegrationRecipeCustody(recipe, func() error { return nil }); err != nil {
				return err
			}
		}
		if *interruptReviewer && (*mission == "" || *workerSocket == "") {
			return errors.New("reviewer interruption requires an initialized mission and --worker-socket")
		}
		if *interruptWriter && *writableProfile == "" {
			return errors.New("writer interruption requires --writable-worker-profile")
		}
		if *workspaceWriters && (*writableProfile == "" || *artifactGit == "") {
			return errors.New("managed workspace writers require a writable profile and approved artifact Git")
		}
		if *pauseManagedGoal && !*workspaceWriters {
			return errors.New("managed Goal pause requires --workspace-writers")
		}
		if *retireManaged && !*workspaceWriters {
			return errors.New("managed writer retirement requires --workspace-writers")
		}
		if *captureWorkspaces && !*workspaceWriters {
			return errors.New("workspace artifact capture requires --workspace-writers")
		}
		if *cleanupWorkspaces && (*mission == "" || *artifactGit == "" || (!*workspaceWriters &&
			(*ceiling != 1 || *dispatchCodex != "" || *workerSocket != "" || *writableProfile != "" || *recoverWriterProfile != "" || *amendObjective || *interruptReviewer || *interruptWriter))) {
			return errors.New("workspace cleanup requires an existing mission and approved Git, with either managed writers or cleanup-only authority and a ceiling of one")
		}
		if *recoverWriterProfile != "" {
			if *mission == "" || *workerSocket == "" || *ceiling != 1 || *dispatchCodex != "" || *writableProfile != "" ||
				*interruptReviewer || *amendObjective || *artifactGit != "" {
				return errors.New("writer archive recovery requires --mission, --worker-socket and --max-concurrency 1 with no other native or artifact delegation")
			}
			if err := activation.ValidateWritableWorkspace(binding.Manifest, *recoverWriterProfile); err != nil {
				return err
			}
		}
		if *writableProfile != "" {
			if *mission == "" || *workerSocket == "" || *dispatchCodex == "" || (!*workspaceWriters && *ceiling != 1) {
				return errors.New("writable worker delegation requires --mission, --worker-socket, --dispatch-codex and --max-concurrency 1")
			}
			if err := activation.ValidateWritableWorkspace(binding.Manifest, *writableProfile); err != nil {
				return err
			}
		}
		if *snapshotProfile != "" {
			if err := activation.ValidateWritableWorkspace(binding.Manifest, *snapshotProfile); err != nil {
				return err
			}
		}
		if *workspacePool != "" {
			if err := checkCoordinatorWorktreePool(binding.Manifest, *workspacePool, *writableProfile, *workerSocket); err != nil {
				return err
			}
			g := committedArtifactGit{executable: *artifactGit, root: binding.Manifest.ProjectRoot}
			if err := verifyWorkspaceBase(g, *workspaceBase); err != nil {
				return err
			}
		}
		if *stableWorkspace || binding.HasStableWorkspace() {
			err = db.WithDispatchLock(func() error {
				current, err := activation.BindCoordinator(*root)
				if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != project {
					return errors.New("coordinator workspace setup lost its project binding")
				}
				approved, err := current.ApprovedSession()
				if err != nil || approved != session {
					return errors.New("coordinator workspace setup lost its approved enrollment")
				}
				workspace, err = current.PrepareStableWorkspace()
				return err
			})
		} else {
			workspace, err = binding.PrepareWorkspace(current.Version + 1)
		}
		if err != nil {
			return err
		}
		var grant store.CoordinatorGrant
		if *recoverWriterProfile != "" {
			grant, err = db.IssueCoordinatorWriterRecoveryGrant(project, *mission, session, *expected, *workerSocket, *recoverWriterProfile)
		} else if *writableProfile != "" {
			grant, err = db.IssueCoordinatorWritableWorkerGrant(store.CoordinatorGrant{
				ProjectID: project, MissionID: *mission, SessionID: session, MaxConcurrency: *ceiling,
				CodexExecutable: *dispatchCodex, NativeSocket: *workerSocket, ArtifactGitExecutable: *artifactGit,
				AllowObjectiveAmendment: *amendObjective, AllowReviewerInterrupt: *interruptReviewer, WritableCodexProfile: *writableProfile,
				AllowWriterInterrupt:   *interruptWriter,
				WorkspaceWriters:       *workspaceWriters,
				MaxProvisionAttempts:   *provisionAttempts,
				AllowManagedGoalPause:  *pauseManagedGoal,
				AllowManagedRetirement: *retireManaged,
				AllowWorkspaceCleanup:  *cleanupWorkspaces,
				AllowSnapshotCleanup:   *cleanupSnapshots,
				AllowScratchWorkspace:  *scratch,
				AllowArtifactWorkspace: *artifacts,
				AllowWorkspaceCapture:  *captureWorkspaces,
				IntegrationTarget:      *integrationTarget,
				AllowIntegrationAccept: *integrationAccept,
				IntegrationRecipePath:  *integrationRecipePath, IntegrationRecipeSHA256: recipeDigest,
				WorkspacePrepareRoot: *workspacePool, WorkspacePrepareBase: *workspaceBase,
				AllowUnusedWorktreeCleanup: *cleanupUnusedWorktrees,
				AllowTeamArtifactAdmission: *teamArtifacts,
				AllowOpenEndedGit:          *openEndedGit,
				SnapshotReviewerProfile:    *snapshotProfile,
			}, *expected)
		} else if *snapshotProfile != "" {
			grant, err = db.IssueCoordinatorSnapshotReviewerGrant(store.CoordinatorGrant{
				ProjectID: project, MissionID: *mission, SessionID: session, MaxConcurrency: *ceiling,
				CodexExecutable: *dispatchCodex, NativeSocket: *workerSocket, ArtifactGitExecutable: *artifactGit,
				SnapshotReviewerProfile: *snapshotProfile, AllowReviewerInterrupt: *interruptReviewer,
				AllowObjectiveAmendment: *amendObjective, AllowTeamArtifactAdmission: *teamArtifacts,
				IntegrationTarget: *integrationTarget, AllowIntegrationAccept: *integrationAccept,
				IntegrationRecipePath: *integrationRecipePath, IntegrationRecipeSHA256: recipeDigest,
			}, *expected)
		} else if *cleanupSnapshots {
			grant, err = db.IssueCoordinatorSnapshotCleanupGrant(project, *mission, session, *expected, *artifactGit)
		} else if *cleanupWorkspaces {
			grant, err = db.IssueCoordinatorWorkspaceCleanupGrant(project, *mission, session, *expected, *artifactGit)
		} else if *interruptReviewer {
			grant, err = db.IssueCoordinatorReviewerInterruptGrant(store.CoordinatorGrant{
				AllowTeamArtifactAdmission: *teamArtifacts,
				ProjectID:                  project, MissionID: *mission, SessionID: session, MaxConcurrency: *ceiling,
				CodexExecutable: *dispatchCodex, NativeSocket: *workerSocket, ArtifactGitExecutable: *artifactGit,
				AllowObjectiveAmendment: *amendObjective,
				IntegrationTarget:       *integrationTarget,
				AllowIntegrationAccept:  *integrationAccept,
				IntegrationRecipePath:   *integrationRecipePath, IntegrationRecipeSHA256: recipeDigest,
			}, *expected)
		} else if *integrationTarget != "" {
			grant, err = db.IssueCoordinatorIntegrationGrant(store.CoordinatorGrant{
				AllowTeamArtifactAdmission: *teamArtifacts,
				ProjectID:                  project, MissionID: *mission, SessionID: session, MaxConcurrency: *ceiling,
				CodexExecutable: *dispatchCodex, NativeSocket: *workerSocket, ArtifactGitExecutable: *artifactGit,
				AllowObjectiveAmendment: *amendObjective, IntegrationTarget: *integrationTarget,
				AllowIntegrationAccept: *integrationAccept,
				IntegrationRecipePath:  *integrationRecipePath, IntegrationRecipeSHA256: recipeDigest,
			}, *expected)
		} else if *teamArtifacts {
			grant, err = db.IssueCoordinatorTeamArtifactGrant(project, *mission, session, *expected, *ceiling, *dispatchCodex, *workerSocket, *artifactGit, *amendObjective)
		} else if *artifactGit != "" {
			grant, err = db.IssueCoordinatorArtifactGrant(project, *mission, session, *expected, *ceiling, *dispatchCodex, *workerSocket, *artifactGit, *amendObjective)
		} else if *amendObjective {
			grant, err = db.IssueCoordinatorObjectiveGrant(project, *mission, session, *expected, *ceiling, *dispatchCodex, *workerSocket)
		} else if *mission == "" {
			grant, err = db.IssueCoordinatorInitializationGrant(project, session, *expected, *ceiling)
		} else if *workerSocket != "" {
			grant, err = db.IssueCoordinatorRuntimeGrant(project, *mission, session, *expected, *ceiling, *dispatchCodex, *workerSocket)
		} else if *dispatchCodex == "" {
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
	case "approval-panel":
		view, err := activation.ReadApprovalInbox(db, current, func() (activation.NativeAssignmentInventory, error) {
			return activation.InspectNativeAssignmentInventory(context.Background(), binding, current)
		})
		if err != nil {
			return err
		}
		return activation.RenderApprovalPanel(os.Stdout, view)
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

// Read membership is limited to explicitly scoped disposable qualification grants.
func disposableProjectReadMembership(binding activation.CoordinatorBinding, grant store.CoordinatorGrant) bool {
	m := binding.Manifest
	if m.Profile != "disposable" || m.Autostart || m.LoopScheduleID != "" || m.LoopRegistrationPending ||
		!binding.HasStableWorkspace() || !grant.Active || grant.MissionID == "" {
		return false
	}
	if m.DispatchMode == "MANUAL" {
		return grant == (store.CoordinatorGrant{
			ProjectID: grant.ProjectID, MissionID: grant.MissionID, SessionID: grant.SessionID,
			Version: grant.Version, MaxConcurrency: grant.MaxConcurrency, Active: true,
		})
	}
	return m.DispatchMode == "ACTIVE" && m.CanaryVerified && m.TaskCanaryVerified &&
		m.NativeDelivery == "PASS" && m.Scheduler == "PASS" && grant.WorkspaceWriters &&
		grant.CodexExecutable != "" && grant.NativeSocket != "" && grant.WorkspacePrepareRoot != "" &&
		!grant.InitializeMission && !grant.WorkspaceCleanupOnly() && !grant.WriterArchiveRecoveryOnly()
}

func runCoordinatorProjectReadMembership(args []string) error {
	return runCoordinatorProjectReadMembershipOperation("project-read-membership", args)
}

func runCoordinatorProjectReadMembershipOperation(operation string, args []string) error {
	f := flag.NewFlagSet("coordinator "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "approved disposable project root")
	version := f.Int("expected-version", -1, "current coordinator grant version")
	revision := f.Int("expected-membership-revision", -1, "current read membership revision, zero for initial issue")
	confirm := f.Bool("confirm", false, "explicitly authorize this read membership change")
	var peers repeatedStrings
	f.Var(&peers, "peer-mission", "exact authorized peer mission; repeat for each peer; omit to revoke")
	var targets repeatedStrings
	f.Var(&targets, "mission-target", "exact mission and independently authorized local target, mission=ref; repeat")
	total := f.Int("max-total-provisions", 0, "cumulative rotation provision ceiling")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !*confirm || *version < 1 || *revision < 0 {
		return errors.New("project read membership requires confirmation and exact grant and membership versions")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	session, err := binding.ApprovedSession()
	if err != nil {
		return err
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	grant, err := db.CoordinatorGrant(binding.Manifest.ProjectID)
	if err != nil {
		return err
	}
	if grant.Version != *version || grant.SessionID != session || !disposableProjectReadMembership(binding, grant) {
		return errors.New("project read membership requires a current eligible stable disposable grant")
	}
	if operation == "authorize-rotation" {
		if len(peers) != 0 {
			return errors.New("rotation cannot change read membership")
		}
		roster := []store.RotationMission{}
		for _, target := range targets {
			mission, ref, ok := strings.Cut(target, "=")
			if !ok {
				return errors.New("mission-target requires mission=ref")
			}
			roster = append(roster, store.RotationMission{MissionID: mission, IntegrationTarget: ref})
		}
		if binding.Manifest.DispatchMode != "ACTIVE" {
			return errors.New("rotation requires active disposable delivery")
		}
		if err := db.AuthorizeMissionRotation(grant, *revision, roster, *total); err != nil {
			return err
		}
		view, err := db.MissionRotationView(grant)
		if err != nil {
			return err
		}
		fmt.Println(store.Marshal(view))
		return nil
	}
	if len(targets) != 0 || *total != 0 {
		return errors.New("rotation options require authorize-rotation")
	}
	membership, err := db.SetCoordinatorProjectReadMembership(grant, *revision, peers)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(membership))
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
	if err := binding.CheckPinnedWorkspace(version); err != nil {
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
	return bindCoordinatorTools(root, binding, db, grant), nil
}

func bindCoordinatorTools(root string, binding activation.CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant) *mcp.Server {
	server := &mcp.Server{Store: db, Project: grant.ProjectID, Coordinator: &grant,
		ProjectRuntime: func() (string, activation.SchedulerObservation) {
			return activation.ObservedProjectRuntime(binding.Database, grant.ProjectID)
		}}
	if grant.ArtifactGitExecutable != "" {
		if runtime.GOOS == "windows" && (grant.WorkspaceWriters || grant.AllowWorkspaceCleanup) {
			server.ObserveWorkspaceStorage = func() (any, error) {
				return observeCoordinatorWorkspaceStorage(db, binding, grant)
			}
		}
		if grant.WorkspacePrepareRoot != "" {
			server.PrepareWorkspace = func(request, workstream, strategy string) (store.Workspace, error) {
				return prepareCoordinatorWorkspace(db, binding, grant, request, workstream, strategy)
			}
			if grant.SnapshotReviewerProfile != "" && grant.AllowWorkspaceCapture {
				server.PrepareCaptureSnapshot = func(request, source, task string) (store.Workspace, error) {
					return prepareCoordinatorCaptureSnapshot(db, binding, grant, request, source, task)
				}
			}
		}
		if grant.AllowWorkspaceCapture {
			server.CaptureWorkspaceArtifact = func(workspace, task string, version int) (store.WorkspaceArtifactCapture, error) {
				return prepareCoordinatorWorkspaceArtifact(db, binding, grant, workspace, task, version)
			}
			server.ReadAcceptedCommittedArtifact = func(task, evidence, path string) (store.AcceptedCommittedArtifact, error) {
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return store.AcceptedCommittedArtifact{}, err
				}
				git := committedArtifactGit{root: binding.Manifest.ProjectRoot, executable: grant.ArtifactGitExecutable}
				artifact, err := db.CoordinatorReadCommittedArtifactFile(grant, task, evidence, path, git.root, git.readArtifactBlobWithMode)
				if err != nil {
					return store.AcceptedCommittedArtifact{}, err
				}
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return store.AcceptedCommittedArtifact{}, err
				}
				return artifact, nil
			}
		}
		if grant.AllowArtifactWorkspace {
			server.CaptureDirectoryDeliverable = func(id, digest string, version int) (store.DirectoryDeliverable, error) {
				return captureDirectoryDeliverable(db, binding, grant, id, digest, version)
			}
		}
		if grant.IntegrationTarget != "" {
			if grant.AllowIntegrationAccept {
				server.AcceptIntegration = func(id, revision string, continueAfter bool) (store.IntegrationAcceptance, error) {
					return acceptCoordinatorIntegration(db, binding, grant, id, revision, continueAfter)
				}
			}
			server.ObserveIntegrationInputs = func() (map[string]any, error) {
				return observeCoordinatorIntegrationInputs(db, binding, grant)
			}
			server.PrepareIntegration = func(request, left, right, base string) (store.IntegrationCandidate, error) {
				return prepareCoordinatorIntegration(db, binding, grant, request, left, right, base)
			}
			if grant.IntegrationRecipeSHA256 != "" {
				server.CheckIntegration = func(id, revision string) (map[string]any, error) {
					return checkCoordinatorIntegration(db, binding, grant, id, revision)
				}
			}
		}
		if grant.AllowWorkspaceCleanup {
			server.CleanupWorkspace = func(id string, version int) (store.Workspace, error) {
				return cleanupCoordinatorWorkspace(db, binding, grant, id, version, false)
			}
			server.ConfirmPendingWorkspaceCleanup = func() (string, error) {
				return confirmPendingCoordinatorCleanup(db, binding, grant)
			}
		}
		server.PreviewWorkspaceCleanup = func(id string) (any, error) {
			if !workspaceIDPattern.MatchString(id) {
				return nil, errors.New("workspace cleanup preview requires the exact workspace UUID")
			}
			checkBinding := func() error {
				current, err := activation.BindCoordinator(root)
				if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
					return errors.New("coordinator database binding changed")
				}
				if approved, err := current.ApprovedSession(); err != nil || approved != grant.SessionID {
					return errors.New("coordinator enrollment binding changed")
				}
				return nil
			}
			if err := checkBinding(); err != nil {
				return nil, err
			}
			w, obligation, capture, err := db.CoordinatorWorkspaceCleanup(grant, id)
			if err != nil {
				return nil, err
			}
			m := binding.Manifest
			if (w.Strategy != "GIT_WORKTREE" && w.Strategy != "READ_ONLY_SNAPSHOT" && !store.IsDirectoryWorkspace(w.Strategy)) ||
				w.ID != filepath.Base(w.Directory) || !sameArtifactPath(m.ProjectRoot, w.Repository) || !safeWorkspaceParent(m, filepath.Dir(w.Directory)) {
				return nil, errors.New("workspace is outside its installed project or approved directory boundary")
			}
			git := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: m.ProjectRoot}
			outcome := obligation
			if w.Strategy == "READ_ONLY_SNAPSHOT" && outcome == "" {
				outcome, err = previewRevisionSnapshot(git, w)
			} else if store.IsDirectoryWorkspace(w.Strategy) && outcome == "" {
				outcome, err = previewDirectoryWorkspace(db, w)
			} else if outcome == "" || capture.Revision != "" {
				outcome, err = inspectPreservedWorkspaceCleanup(git, w, capture)
			}
			if err != nil {
				return nil, err
			}
			if err := checkBinding(); err != nil {
				return nil, err
			}
			if current, currentObligation, currentCapture, err := db.CoordinatorWorkspaceCleanup(grant, id); err != nil || current != w || currentObligation != obligation || currentCapture != capture {
				return nil, errors.New("workspace changed during cleanup inspection")
			}
			result := map[string]any{"workspace_id": id, "state": w.State, "version": w.Version, "cleanup": outcome, "retry_at": w.RetryAt, "cleanup_attempts": w.Attempts, "reason": w.Reason}
			if w.Strategy == "READ_ONLY_SNAPSHOT" {
				result["cleanup_authority"] = "OPERATOR_CONFIRMATION"
				if snapshotCleanupInPool(binding.Manifest, grant, w) {
					if proof, err := db.CoordinatorSnapshotCleanupSource(grant, w); err == nil &&
						checkCoordinatorWorktreePool(binding.Manifest, filepath.Dir(w.Directory), proof.Profile, proof.Socket) == nil {
						result["cleanup_authority"] = "DELEGATED_SNAPSHOT_CLEANUP"
					}
				}
			}
			if store.IsDirectoryWorkspace(w.Strategy) {
				result["cleanup_authority"] = "OPERATOR_CONFIRMATION"
				if db.CoordinatorScratchCleanup(grant, w) == nil {
					result["cleanup_authority"] = "DELEGATED_EMPTY_SCRATCH_CLEANUP"
					if w.Strategy == "ARTIFACT_DIRECTORY" {
						result["cleanup_authority"] = "DELEGATED_ARTIFACT_DIRECTORY_CLEANUP"
					}
				}
			}
			return result, nil
		}
		verify := func(taskID string, version int, revision string, continuation bool) (map[string]any, error) {
			current, err := activation.BindCoordinator(root)
			if err != nil {
				return nil, err
			}
			if current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
				return nil, errors.New("coordinator database binding changed")
			}
			approvedSession, err := current.ApprovedSession()
			if err != nil || approvedSession != grant.SessionID {
				return nil, errors.New("coordinator enrollment binding changed")
			}
			reader := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: current.Manifest.ProjectRoot}
			target, err := db.CoordinatorCommittedArtifactTarget(grant, taskID)
			if err != nil {
				if !continuation && grant.AllowOpenEndedGit {
					replay, replayErr := replayOpenEndedGitAcceptance(db, reader, grant, taskID, version, revision)
					if replayErr != nil {
						return nil, replayErr
					}
					if replay != nil {
						if bindingErr := checkCoordinatorEffectBinding(binding, grant); bindingErr != nil {
							return nil, bindingErr
						}
						return replay, nil
					}
				}
				return nil, err
			}
			if target.OpenEndedScope != "" {
				return verifyOpenEndedGitAcceptance(db, reader, grant, target, version, revision, continuation)
			}
			return reader.verify(target, version, revision, func(observation store.CommittedArtifactObservation, confirmHead func() error) (string, error) {
				if continuation {
					return db.CoordinatorAcceptArtifactForContinuation(grant, target, observation, confirmHead)
				}
				return db.CoordinatorAcceptCommittedArtifact(grant, target, observation, confirmHead)
			})
		}
		if !grant.WorkspaceCleanupOnly() {
			server.VerifyArtifact = func(taskID string, version int, revision string) (map[string]any, error) {
				return verify(taskID, version, revision, false)
			}
		}
		if grant.CodexExecutable != "" {
			server.VerifyArtifactForContinuation = func(taskID string, version int, revision string) (map[string]any, error) {
				return verify(taskID, version, revision, true)
			}
		}
	}
	var verifySnapshot func(store.Workspace) error
	if grant.SnapshotReviewerProfile != "" {
		verifySnapshot = snapshotRevisionVerifier(binding.Manifest.ProjectRoot, grant.ArtifactGitExecutable)
	}
	if grant.CodexExecutable != "" {
		server.DispatchMission = func(requestID string) (map[string]any, error) {
			current, err := activation.BindCoordinator(root)
			if err != nil {
				return nil, err
			}
			if current.Database != binding.Database {
				return nil, errors.New("coordinator database binding changed")
			}
			return activation.ContinueDelegatedMissionWithSnapshotVerifier(current.Manifest, grant, requestID, verifySnapshot)
		}
	}
	if grant.CodexExecutable != "" && grant.WorkspaceWriters {
		server.FillApprovedReviewCapacity = func(evidenceID string) (store.MissionDispatchBatch, error) {
			if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
				return store.MissionDispatchBatch{}, err
			}
			return activation.FillApprovedReviewCapacity(binding, grant, evidenceID, verifySnapshot)
		}
		server.FillCapacity = func(requestID string, limit int) (store.MissionDispatchBatch, error) {
			return activation.FillDelegatedCapacity(binding, grant, requestID, limit, verifySnapshot)
		}
		server.FillAcceptedCapacity = func(evidenceID string, limit int) (store.MissionDispatchBatch, error) {
			if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
				return store.MissionDispatchBatch{}, err
			}
			return activation.FillAcceptedArtifactCapacity(binding, grant, evidenceID, limit, verifySnapshot)
		}
	}
	if grant.NativeSocket != "" {
		if grant.AllowManagedRetirement || grant.WriterArchiveRecoveryOnly() {
			server.RetireCompletedManagedWriter = func(reservationID string, cleanup bool) (any, error) {
				return retireCoordinatorManagedWriter(db, binding, grant, reservationID, cleanup)
			}
		}
		if grant.WritableCodexProfile != "" && !grant.WorkspaceWriters {
			server.RetireUnusedWriter = func(reservationID string) (any, error) {
				return activation.RetireUnusedWritableWorker(binding, grant, reservationID)
			}
		}
		if grant.CodexExecutable != "" && grant.WorkspaceWriters {
			if grant.FreshWriterDelegated() {
				server.LaunchFreshWriter = func(request, workspaceID, taskID string, version int, resume bool) (map[string]any, error) {
					if !workspaceIDPattern.MatchString(workspaceID) {
						return nil, errors.New("fresh writer requires an exact workspace UUID")
					}
					return activation.LaunchFreshWriter(binding, grant, request, workspaceID, taskID, version, resume,
						func(m activation.Manifest, w store.Workspace) error {
							if w.Strategy == "ARTIFACT_DIRECTORY" {
								return checkDirectoryWriterProvisioningSource(m, grant, w)
							}
							if err := checkWorktreeProvisioningSource(m, grant.ArtifactGitExecutable, w); err != nil {
								return err
							}
							origin, capture, found, err := db.CaptureRepairSource(grant, taskID)
							if err != nil || !found {
								return err
							}
							if w.BaseRevision != origin.BaseRevision || filepath.Dir(w.Directory) != grant.WorkspacePrepareRoot {
								return errors.New("capture repair requires a worktree at the rejected candidate's approved base and pool")
							}
							return verifyCaptureRepairSource(grant.ArtifactGitExecutable, m.ProjectRoot, origin, capture)
						})
				}
			}
			server.AdoptUnassignedWriter = func(reservationID string) (store.NativeWorkerReservation, error) {
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return store.NativeWorkerReservation{}, err
				}
				return activation.AdoptUnassignedWorkspaceWriter(binding, grant, reservationID)
			}
			server.ProvisionWorkspaceWriter = func(request, workspaceID, taskID string, version int) (store.NativeWorkerReservation, error) {
				if !workspaceIDPattern.MatchString(workspaceID) {
					return store.NativeWorkerReservation{}, errors.New("writer provisioning requires an exact workspace UUID")
				}
				current, err := activation.BindCoordinator(root)
				if err != nil || current.Database != binding.Database {
					return store.NativeWorkerReservation{}, errors.New("coordinator database binding changed")
				}
				var result store.NativeWorkerReservation
				err = db.WithWorkspaceLock(workspaceID, func() error {
					var provisionErr error
					result, provisionErr = activation.ProvisionDelegatedWorkspaceWriter(current, grant, request, workspaceID, taskID, version,
						func(w store.Workspace) error {
							if store.IsDirectoryWorkspace(w.Strategy) {
								return checkDirectoryWriterProvisioningSource(current.Manifest, grant, w)
							}
							return checkWorktreeProvisioningSource(current.Manifest, grant.ArtifactGitExecutable, w)
						})
					return provisionErr
				})
				return result, err
			}
		} else if grant.CodexExecutable != "" && grant.WritableCodexProfile != "" {
			server.ProvisionImplementation = func(requestID string) (store.NativeWorkerReservation, error) {
				current, err := activation.BindCoordinator(root)
				if err != nil {
					return store.NativeWorkerReservation{}, err
				}
				if current.Database != binding.Database {
					return store.NativeWorkerReservation{}, errors.New("coordinator database binding changed")
				}
				return activation.ProvisionDelegatedImplementation(current, grant, requestID)
			}
		}
		if grant.AllowReviewerInterrupt || grant.AllowWriterInterrupt || grant.AllowManagedGoalPause {
			checkEnrollment := func() error {
				current, err := activation.BindCoordinator(root)
				if err != nil {
					return err
				}
				approved, err := current.ApprovedSession()
				if err != nil || approved != grant.SessionID || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
					return errors.New("native worker control requires the bound coordinator")
				}
				return nil
			}
			if grant.AllowReviewerInterrupt {
				server.InterruptReviewer = func(reservationID, turnID, requestID string) (store.NativeInterruptAttempt, error) {
					return db.CoordinatorInterruptReviewer(grant, reservationID, turnID, requestID, checkEnrollment,
						func(socket, thread, turn string) (nativecontrol.InterruptResult, error) {
							workspace := binding.Manifest.ProjectRoot
							snapshot, found, err := db.NativeReviewerWorkspace(grant, thread)
							if err != nil || (found && activation.ValidateSnapshotReviewerRoute(binding.Manifest, snapshot.Workspace, snapshot.Profile) != nil) {
								return nativecontrol.InterruptResult{State: nativecontrol.Mismatch, Reason: "snapshot_reviewer_binding_unconfirmed", ThreadID: thread, TurnID: turn}, nil
							}
							if found {
								workspace = snapshot.Workspace.Directory
							}
							return nativecontrol.InterruptTurn(context.Background(), socket, workspace, thread, turn)
						})
				}
			}
			if grant.AllowWriterInterrupt {
				server.InterruptWriter = func(reservationID, turnID, requestID string) (store.NativeInterruptAttempt, error) {
					return db.CoordinatorInterruptWriter(grant, reservationID, turnID, requestID, checkEnrollment,
						func(socket, thread, turn string) (nativecontrol.InterruptResult, error) {
							workspace := binding.Manifest.ProjectRoot
							if grant.WorkspaceWriters {
								writer, found, err := db.NativeWriterWorkspace(grant, thread)
								if err != nil || !found || activation.ValidateManagedWriterRoute(binding.Manifest, writer.Workspace, grant.WritableCodexProfile) != nil {
									return nativecontrol.InterruptResult{State: nativecontrol.Mismatch, Reason: "workspace_write_paths_unavailable", ThreadID: thread, TurnID: turn}, nil
								}
								workspace = writer.Workspace.Directory
							}
							return nativecontrol.InterruptWritableTurn(context.Background(), socket, workspace, grant.WritableCodexProfile, thread, turn)
						})
				}
			}
			if grant.AllowManagedGoalPause {
				server.PauseManagedWriterGoal = func(reservationID, requestID string) (store.NativeGoalPauseAttempt, error) {
					return db.CoordinatorPauseManagedWriterGoal(grant, reservationID, requestID, checkEnrollment,
						func(socket, thread, _ string, _ int64) (nativecontrol.GoalEditResult, error) {
							writer, found, err := db.NativeWriterWorkspace(grant, thread)
							if err != nil || !found || activation.ValidateManagedWriterRoute(binding.Manifest, writer.Workspace, grant.WritableCodexProfile) != nil {
								return nativecontrol.GoalEditResult{State: nativecontrol.Mismatch, Reason: "workspace_write_paths_unavailable", ThreadID: thread}, nil
							}
							return nativecontrol.PauseManagedWriterGoal(context.Background(), socket, writer.Workspace.Directory, grant.WritableCodexProfile, thread)
						})
				}
			}
		}
		if grant.CodexExecutable != "" {
			server.RetryDirective = func(outboxID, requestID string) (map[string]any, error) {
				current, err := activation.BindCoordinator(root)
				if err != nil {
					return nil, err
				}
				if current.Database != binding.Database {
					return nil, errors.New("coordinator database binding changed")
				}
				return activation.RetryDelegatedDirectiveWithSnapshotVerifier(current.Manifest, grant, outboxID, requestID, verifySnapshot)
			}
		}
		server.InspectWorker = func(reservationID string) (any, error) {
			current, err := activation.BindCoordinator(root)
			if err != nil {
				return nil, err
			}
			if current.Database != binding.Database {
				return nil, errors.New("coordinator database binding changed")
			}
			return activation.InspectDelegatedWorker(current, grant, reservationID)
		}
		if !grant.WorkspaceCleanupOnly() && !grant.WriterArchiveRecoveryOnly() {
			server.InspectNativeAssignments = func(ctx context.Context) (activation.NativeAssignmentInventory, error) {
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return activation.NativeAssignmentInventory{}, err
				}
				return activation.InspectNativeAssignmentInventory(ctx, binding, grant)
			}
		}
	}
	if grant.NativeSocket != "" && !grant.WriterArchiveRecoveryOnly() {
		if !grant.WorkspaceCleanupOnly() && (grant.WorkspaceWriters || grant.SnapshotReviewerProfile != "") {
			server.RecoverFreshExecution = func(reservation string) (map[string]any, error) {
				if !workspaceIDPattern.MatchString(reservation) {
					return nil, errors.New("fresh recovery requires an exact reservation UUID")
				}
				return activation.RecoverFreshExecution(binding, grant, reservation)
			}
		}
		if grant.SnapshotReviewerProfile != "" {
			if !grant.WorkspaceCleanupOnly() {
				server.SettleCaptureReview = func(reservation, evidence string, failedOnly bool) (map[string]any, error) {
					if !workspaceIDPattern.MatchString(reservation) || !workspaceIDPattern.MatchString(evidence) {
						return nil, errors.New("capture review settlement requires exact reservation and evidence UUIDs")
					}
					return activation.SettleCaptureReview(binding, grant, reservation, evidence, failedOnly)
				}
			}
			server.LaunchFreshSnapshotReviewer = func(request, workspace, task string, version int, resume bool) (map[string]any, error) {
				if !workspaceIDPattern.MatchString(workspace) {
					return nil, errors.New("fresh reviewer requires an exact workspace UUID")
				}
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return nil, err
				}
				return activation.LaunchFreshSnapshotReviewer(binding, grant, request, workspace, task, version, resume, verifySnapshot)
			}
			server.ProvisionSnapshotReviewer = func(request, workspace, task string, version int) (store.NativeWorkerReservation, error) {
				if !workspaceIDPattern.MatchString(workspace) {
					return store.NativeWorkerReservation{}, errors.New("reviewer provisioning requires an exact workspace UUID")
				}
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return store.NativeWorkerReservation{}, err
				}
				return activation.ProvisionDelegatedSnapshotReviewer(binding, grant, request, workspace, task, version, verifySnapshot)
			}
		}
		server.RetireReviewer = func(reservationID string) (any, error) {
			current, err := activation.BindCoordinator(root)
			if err != nil {
				return nil, err
			}
			if current.Database != binding.Database {
				return nil, errors.New("coordinator database binding changed")
			}
			if grant.SnapshotReviewerProfile != "" {
				if item, _, err := db.CoordinatorNativeWorker(grant, reservationID); err != nil || item.WorkspaceID != "" {
					return activation.ArchiveDelegatedSnapshotReviewer(current, grant, reservationID)
				}
			}
			return activation.RetireDelegatedReviewer(current, grant, reservationID)
		}
		server.ProvisionReviewer = func(requestID string) (store.NativeWorkerReservation, error) {
			current, err := activation.BindCoordinator(root)
			if err != nil {
				return store.NativeWorkerReservation{}, err
			}
			if current.Database != binding.Database {
				return store.NativeWorkerReservation{}, errors.New("coordinator database binding changed")
			}
			return activation.ProvisionDelegatedReviewer(current, grant, requestID)
		}
	}
	return server
}

func retireCoordinatorManagedWriter(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant, reservationID string, cleanup bool) (any, error) {
	if cleanup && !grant.AllowWorkspaceCleanup {
		return nil, errors.New("managed writer cleanup requires separate workspace cleanup delegation")
	}
	status, err := activation.RetireCompletedManagedWriter(binding, grant, reservationID)
	if err != nil || !cleanup {
		return status, err
	}
	type cleanupResult struct {
		WorkspaceID string `json:"workspace_id"`
		State       string `json:"state"`
		Version     int    `json:"version,omitempty"`
		Attempts    int    `json:"cleanup_attempts,omitempty"`
	}
	result := struct {
		activation.WorkerStatus
		Cleanup cleanupResult `json:"workspace_cleanup"`
	}{WorkerStatus: status, Cleanup: cleanupResult{WorkspaceID: status.Provision.WorkspaceID, State: "AWAITING_ARCHIVE"}}
	if status.Execution != "OBSERVED_ARCHIVED" && status.Execution != "ARCHIVE_RECORDED" {
		return result, nil
	}
	result.Cleanup.State = "UNCONFIRMED"
	w, obligation, _, err := db.CoordinatorWorkspaceCleanup(grant, status.Provision.WorkspaceID)
	if err != nil {
		return result, nil
	}
	if obligation == "RETENTION_PINNED" {
		result.Cleanup.State = obligation
		return result, nil
	}
	settled, err := cleanupCoordinatorWorkspace(db, binding, grant, w.ID, w.Version, false)
	if err == nil {
		result.Cleanup = cleanupResult{WorkspaceID: settled.ID, State: settled.State, Version: settled.Version, Attempts: settled.Attempts}
	}
	return result, nil
}

func confirmPendingCoordinatorCleanup(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant) (string, error) {
	items, more, err := db.CoordinatorPendingWorkspaceCleanup(grant)
	if err != nil || len(items) == 0 {
		return "", err
	}
	confirmed := 0
	for _, item := range items {
		w, err := cleanupCoordinatorWorkspace(db, binding, grant, item.ID, item.Version, true)
		if err == nil && w.State == "REMOVED" {
			confirmed++
		}
	}
	return fmt.Sprintf("workspace startup cleanup: confirmed=%d outstanding=%d truncated=%t", confirmed, len(items)-confirmed, more), nil
}

func cleanupCoordinatorWorkspace(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant, id string, version int, confirmOnly bool) (store.Workspace, error) {
	if !grant.AllowWorkspaceCleanup || !workspaceIDPattern.MatchString(id) || version < 1 {
		return store.Workspace{}, errors.New("delegated workspace cleanup requires an exact workspace UUID and positive version")
	}
	var result store.Workspace
	// Respect the same lock order as provisioning and artifact capture. The
	// dispatch lock excludes grant and enrollment changes during the effect.
	err := db.WithWorkspaceLock(id, func() error {
		w, obligation, capture, err := db.CoordinatorWorkspaceCleanup(grant, id)
		if err != nil {
			return err
		}
		if obligation == "RETENTION_PINNED" {
			return errors.New("workspace is pinned for retention")
		}
		if confirmOnly {
			if w.Version != version || w.Attempts < 1 || (w.State != "CLEANUP_PENDING" && w.State != "CLEANUP_RETRY") {
				return core.ErrStaleVersion
			}
			m := binding.Manifest
			if w.ID != filepath.Base(w.Directory) || !sameArtifactPath(m.ProjectRoot, w.Repository) || !safeWorkspaceParent(m, filepath.Dir(w.Directory)) {
				return errors.New("workspace is outside its installed project or approved directory boundary")
			}
			if _, err := os.Lstat(w.Directory); err == nil {
				result = w
				return nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if w.Strategy == "READ_ONLY_SNAPSHOT" {
			result, err = cleanupCoordinatorSnapshot(db, binding, grant, w, version, !confirmOnly)
			return err
		}
		if store.IsDirectoryWorkspace(w.Strategy) {
			result, err = cleanupCoordinatorScratch(db, binding, grant, w, version)
			return err
		}
		unused := capture.Revision == ""
		authorize := func(expected store.Workspace) error {
			current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
			if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID ||
				current.Manifest.ProjectRoot != binding.Manifest.ProjectRoot || current.Manifest.StateRoot != binding.Manifest.StateRoot ||
				current.Manifest.ArtifactRoot != binding.Manifest.ArtifactRoot {
				return errors.New("workspace cleanup binding changed")
			}
			if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
				return errors.New("workspace cleanup requires the approved coordinator")
			}
			observed, _, currentCapture, err := db.CoordinatorWorkspaceCleanup(grant, id)
			if err != nil || observed != expected || currentCapture != capture {
				return errors.New("workspace cleanup authorization or evidence changed")
			}
			if unused {
				if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
					return err
				}
				return db.CoordinatorUnusedWorktreeCleanup(grant, expected)
			}
			return nil
		}
		if err := authorize(w); err != nil {
			return err
		}
		withEffect := func(expected store.Workspace, effect func() error) error {
			return db.WithDispatchLock(func() error {
				if err := authorize(expected); err != nil {
					return err
				}
				return effect()
			})
		}
		m := binding.Manifest
		if w.Strategy != "GIT_WORKTREE" || w.ID != filepath.Base(w.Directory) || !sameArtifactPath(m.ProjectRoot, w.Repository) || !safeWorkspaceParent(m, filepath.Dir(w.Directory)) {
			return errors.New("workspace is outside its installed project or approved directory boundary")
		}
		if w.State != "REMOVED" && w.Version != version {
			return core.ErrStaleVersion
		}
		git := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: m.ProjectRoot}
		// The standing delegation permits the first removal. A later call may
		// settle observed absence, but another removal needs renewed custody.
		result, err = retireWorktree(db, git, w, !confirmOnly && w.State == "READY", withEffect, "")
		return err
	})
	return result, err
}

// openFollowingCoordinatorMCP keeps the transport at one approved workspace.
// Every request uses one immutable grant and its original store fences.
func openFollowingCoordinatorMCP(root string) (*mcp.Server, error) {
	binding, err := activation.BindCoordinator(root)
	if err != nil {
		return nil, err
	}
	if err := binding.CheckStableWorkspace(); err != nil {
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
	read := func() (activation.CoordinatorBinding, store.CoordinatorGrant, error) {
		current, err := activation.BindCoordinator(root)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != binding.Manifest.ProjectID {
			return current, store.CoordinatorGrant{}, errors.New("stable coordinator project binding changed")
		}
		approved, err := current.ApprovedSession()
		if err != nil || approved != session {
			return current, store.CoordinatorGrant{}, errors.New("stable coordinator enrollment changed")
		}
		if err := current.CheckStableWorkspace(); err != nil {
			return current, store.CoordinatorGrant{}, err
		}
		grant, err := db.CoordinatorGrant(current.Manifest.ProjectID)
		if err != nil {
			return current, grant, err
		}
		if grant.SessionID != session {
			return current, grant, errors.New("stable coordinator grant is outside its enrollment")
		}
		return current, grant, db.ValidateCoordinatorGrant(grant)
	}
	current, grant, err := read()
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	bind := func(current activation.CoordinatorBinding, grant store.CoordinatorGrant) *mcp.Server {
		server := bindCoordinatorTools(root, current, db, grant)
		server.RequireGrantVersion = true
		server.ProjectReadMembershipEnabled = disposableProjectReadMembership(current, grant)
		server.ConfirmProjectReadMembership = func() error {
			binding, latest, err := read()
			if err != nil || latest != grant || !disposableProjectReadMembership(binding, latest) {
				return errors.New("disposable project read membership no longer available")
			}
			return nil
		}
		server.RotateMission = func(target, request string, revision int) (store.MissionRotationReceipt, error) {
			if err := server.ConfirmProjectReadMembership(); err != nil {
				return store.MissionRotationReceipt{}, err
			}
			return db.RotateMission(grant, target, request, revision)
		}
		return server
	}
	active := bind(current, grant)
	server := &mcp.Server{Store: db, ConfirmPendingWorkspaceCleanup: active.ConfirmPendingWorkspaceCleanup}
	server.RefreshCoordinator = func(method, tool string) (*mcp.Server, func() error, error) {
		current, next, err := read()
		if err != nil {
			return nil, nil, err
		}
		if next == grant {
			active.ProjectReadMembershipEnabled = disposableProjectReadMembership(current, next)
			return active, nil, nil
		}
		if next.Version <= grant.Version {
			return nil, nil, errors.New("stable coordinator grant version did not advance")
		}
		if method == "tools/list" {
			return bind(current, next), nil, nil
		}
		if tool != "coordinator_context" {
			return nil, nil, errors.New("coordinator grant changed; read coordinator_context before continuing")
		}
		replacement := bind(current, next)
		return replacement, func() error {
			if err := db.ValidateCoordinatorGrant(next); err != nil {
				return err
			}
			active, grant = replacement, next
			return nil
		}, nil
	}
	return server, nil
}
