package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func runPauseGoal() error {
	f := flag.NewFlagSet("session pause-goal", flag.ContinueOnError)
	root := f.String("project-root", "", "registered project workspace")
	sessionID := f.String("session", "", "exact native UUID of an enrolled reviewer provisioned by the current grant")
	version := f.Int("expected-version", 0, "current coordinator grant version")
	requestID := f.String("request-id", "", "unique operator request ID for this edit")
	objective := f.String("objective", "", "optional new Goal objective")
	budget := f.Int64("token-budget", 0, "optional positive Goal budget in tokens")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if !*confirm || *root == "" || *sessionID == "" || *version < 1 || *requestID == "" || f.NArg() != 0 {
		return errors.New("paused Goal edit requires --confirm, --project-root, --session, --expected-version and --request-id")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	approved, err := binding.ApprovedSession()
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
	if !grant.Active || grant.Version != *version || grant.SessionID != approved || grant.NativeSocket == "" {
		return errors.New("paused Goal edit requires the current active runtime grant for the approved coordinator")
	}
	result, err := db.PauseNativeGoal(grant, *requestID, *sessionID, *objective, *budget,
		func(socketPath, threadID, objective string, budget int64) (nativecontrol.GoalEditResult, error) {
			return nativecontrol.SetPausedGoal(context.Background(), socketPath, binding.Manifest.ProjectRoot, threadID, objective, budget)
		})
	if result.RequestID != "" {
		fmt.Println(store.Marshal(result))
	}
	return err
}

func runGoalReconciliation() error {
	f := flag.NewFlagSet("session reconcile-goal", flag.ContinueOnError)
	root := f.String("project-root", "", "registered project workspace")
	missionID := f.String("mission", "", "mission owning the unresolved Goal request")
	sessionID := f.String("session", "", "exact native session UUID from the original Goal request")
	requestID := f.String("request-id", "", "original Goal request ID")
	reason := f.String("reason", "", "operator disposition of the possible write and its verified or unavailable readback")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if !*confirm || *root == "" || *missionID == "" || *sessionID == "" || *requestID == "" || *reason == "" || f.NArg() != 0 {
		return errors.New("Goal reconciliation requires --confirm, --project-root, --mission, --session, --request-id and --reason")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	db, err := store.Open(binding.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	resolution, err := db.ReconcileNativeGoal(binding.Manifest.ProjectID, *missionID, *sessionID, *requestID, *reason)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(resolution))
	return nil
}
