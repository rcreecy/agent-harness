package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func runNativeInterrupt(args []string) error {
	f := flag.NewFlagSet("session interrupt-turn", flag.ContinueOnError)
	root := f.String("project-root", "", "registered project workspace")
	sessionID := f.String("session", "", "exact enrolled native reviewer UUID")
	turnID := f.String("turn", "", "exact observed native turn UUID")
	version := f.Int("expected-version", 0, "current coordinator grant version")
	requestID := f.String("request-id", "", "unique operator request ID for this interruption")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*confirm || *root == "" || *sessionID == "" || *turnID == "" || *version < 1 || *requestID == "" || f.NArg() != 0 {
		return errors.New("native interruption requires --confirm, --project-root, --session, --turn, --expected-version and --request-id")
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
		return errors.New("native interruption requires the current active runtime grant for the approved coordinator")
	}
	result, err := db.InterruptNativeTurn(grant, *requestID, *sessionID, *turnID,
		func(socketPath, threadID, turnID string) (nativecontrol.InterruptResult, error) {
			workspace := binding.Manifest.ProjectRoot
			snapshot, found, err := db.NativeReviewerWorkspace(grant, threadID)
			if err != nil || (found && activation.ValidateSnapshotReviewerRoute(binding.Manifest, snapshot.Workspace, snapshot.Profile) != nil) {
				return nativecontrol.InterruptResult{State: nativecontrol.Mismatch, Reason: "snapshot_reviewer_binding_unconfirmed", ThreadID: threadID, TurnID: turnID}, nil
			}
			if found {
				workspace = snapshot.Workspace.Directory
			}
			return nativecontrol.InterruptTurn(context.Background(), socketPath, workspace, threadID, turnID)
		})
	if result.RequestID != "" {
		fmt.Println(store.Marshal(result))
	}
	return err
}

func runNativeInterruptReconciliation(args []string) error {
	f := flag.NewFlagSet("session reconcile-interrupt", flag.ContinueOnError)
	root := f.String("project-root", "", "registered project workspace")
	mission := f.String("mission", "", "mission owning the unresolved interruption")
	session := f.String("session", "", "native UUID from the original request")
	turn := f.String("turn", "", "native turn UUID from the original request")
	request := f.String("request-id", "", "original interruption request ID")
	reason := f.String("reason", "", "operator disposition based on independent native and writer observations")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*confirm || *root == "" || *mission == "" || *session == "" || *turn == "" || *request == "" || *reason == "" || f.NArg() != 0 {
		return errors.New("interruption reconciliation requires --confirm, --project-root, --mission, --session, --turn, --request-id and --reason")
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
	result, err := db.ReconcileNativeInterrupt(binding.Manifest.ProjectID, *mission, *session, *turn, *request, *reason)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(result))
	return nil
}
