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

func runNativeStatus() error {
	f := flag.NewFlagSet("session native-status", flag.ContinueOnError)
	root := f.String("project-root", "", "registered project workspace")
	session := f.String("session", "", "exact enrolled native thread UUID")
	socket := f.String("socket", "", "explicit local control socket of the authorized app server")
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if *root == "" || *session == "" || *socket == "" {
		return errors.New("--project-root, --session and --socket are required")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	db, err := store.OpenReadOnly(binding.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	project := binding.Manifest.ProjectID
	role, err := db.SessionRole(project, *session)
	if err != nil || db.RequireEnrolledRole(project, *session, role) != nil {
		return errors.New("native inspection requires an explicitly enrolled session for the project")
	}
	inspection, err := nativecontrol.InspectWithTurn(context.Background(), *socket, binding.Manifest.ProjectRoot, *session)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(map[string]any{
		"project_id": project, "session_id": *session, "registered_role": role, "native_observation": inspection,
	}))
	return nil
}

func runProvisionReconciliation() error {
	f := flag.NewFlagSet("session reconcile-provision", flag.ContinueOnError)
	root := f.String("project-root", "", "registered project workspace")
	mission := f.String("mission", "", "mission owning the unresolved provisioning request")
	requestID := f.String("request-id", "", "original worker provisioning request ID")
	reason := f.String("reason", "", "operator's disposition and observed native state")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if !*confirm {
		return errors.New("explicit operator confirmation is required")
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
	result, err := db.ReconcileNativeWorker(binding.Manifest.ProjectID, *mission, *requestID, *reason)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(result))
	return nil
}
