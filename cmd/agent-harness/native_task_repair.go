package main

import (
	"errors"
	"flag"
	"fmt"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

func runNativeTaskRepair(args []string) error {
	f := flag.NewFlagSet("task repair-native", flag.ContinueOnError)
	root := f.String("project-root", "", "installed project workspace")
	task := f.String("task", "", "blocked task ID")
	outbox := f.String("outbox", "", "exact previous directive ID")
	version := f.Int("expected-version", 0, "current blocked task version")
	generation := f.Int("generation", 0, "quarantined assignment generation")
	request := f.String("request-id", "", "stable repair authorization request ID")
	reason := f.String("reason", "", "independently verified disposition of the previous writer and directive")
	confirm := f.Bool("confirm", false, "confirm the previous writer, checkout and directive are safe for one new execution")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *root == "" || !*confirm || f.NArg() != 0 {
		return errors.New("native repair requires --project-root and --confirm after independently verifying the previous writer, checkout and directive")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	s, err := store.Open(binding.Database)
	if err != nil {
		return err
	}
	defer s.Close()
	result, err := s.AuthorizeNativeTaskRepair(binding.Manifest.ProjectID, *task, *outbox, *request, *reason, *version, *generation)
	if err != nil {
		return err
	}
	result["ok"] = true
	fmt.Println(store.Marshal(result))
	return nil
}

func runManagedRepairArchive(args []string) error {
	f := flag.NewFlagSet("task archive-interrupted-writer", flag.ContinueOnError)
	root := f.String("project-root", "", "installed project workspace")
	outbox := f.String("outbox", "", "exact settled previous directive ID")
	turn := f.String("turn", "", "exact observed terminal native turn ID")
	terminalUnhanded := f.Bool("completed-unhanded-artifact", false, "verify and archive an exact completed fresh artifact writer with no recorded handoff")
	confirm := f.Bool("confirm-exclusive-runtime-custody", false, "confirm exclusive custody of the private runtime and retained workspace")
	abandon := f.String("abandon-after-runtime-restart", "", "exact reserved archive attempt ID; confirm that the original runtime exited and restarted on the same socket and profile")
	if err := f.Parse(args); err != nil {
		return err
	}
	invalidAbandon := false
	f.Visit(func(option *flag.Flag) {
		if option.Name == "abandon-after-runtime-restart" {
			invalidAbandon = strings.TrimSpace(*abandon) == ""
		}
	})
	if invalidAbandon {
		return errors.New("archive abandonment requires the exact nonempty attempt ID")
	}
	if *root == "" || *outbox == "" || *turn == "" || !*confirm || f.NArg() != 0 {
		return errors.New("repair archive requires the installed project, exact directive and terminal turn, and confirmed exclusive runtime custody")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	result, err := activation.ArchiveManagedWriterForRepair(binding, *outbox, *turn, *abandon, *terminalUnhanded)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(result))
	if result.Execution != "OBSERVED_ARCHIVED" && result.Execution != "ARCHIVE_RECORDED" && result.Execution != "ARCHIVE_ABANDONED" {
		return errors.New("managed writer archive is unconfirmed; retain the workspace and reconcile the same inputs")
	}
	return nil
}
