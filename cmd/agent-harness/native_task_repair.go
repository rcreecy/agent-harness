package main

import (
	"errors"
	"flag"
	"fmt"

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
