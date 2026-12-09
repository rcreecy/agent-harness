package main

import (
	"flag"
	"fmt"
	"os"

	"agent-harness/internal/store"
)

func runTaskBlock(db *store.Store, operation string) {
	f := flag.NewFlagSet("task "+operation, flag.ExitOnError)
	project := f.String("project", "", "project id")
	task := f.String("task", "", "task id")
	version := f.Int("expected-version", 0, "current task version")
	confirm := f.Bool("confirm", false, "explicit operator authorization")
	var cause, detail, condition, resolution *string
	if operation == "block" {
		cause = f.String("cause", "", "blocker classification")
		detail = f.String("detail", "", "observed blocker")
		condition = f.String("unblock-condition", "", "required condition for recovery")
	} else {
		resolution = f.String("resolution", "", "observed resolution of the blocker")
	}
	_ = f.Parse(os.Args[3:])
	if !*confirm {
		fmt.Fprintln(os.Stderr, "--confirm is required")
		os.Exit(2)
	}
	var result map[string]any
	var err error
	if operation == "block" {
		result, err = db.BlockTask(*project, *task, *version, *cause, *detail, *condition)
	} else {
		result, err = db.UnblockTask(*project, *task, *version, *resolution)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(result))
}

func runTaskPrioritize(db *store.Store) {
	f := flag.NewFlagSet("task prioritize", flag.ExitOnError)
	project := f.String("project", "", "project id")
	task := f.String("task", "", "task id")
	version := f.Int("expected-version", 0, "current task version")
	priority := f.Int("priority", 0, "priority, higher values are selected first")
	confirm := f.Bool("confirm", false, "explicit operator authorization")
	_ = f.Parse(os.Args[3:])
	var supplied bool
	f.Visit(func(arg *flag.Flag) { supplied = supplied || arg.Name == "priority" })
	if !*confirm || !supplied {
		fmt.Fprintln(os.Stderr, "--confirm and --priority are required")
		os.Exit(2)
	}
	result, err := db.SetTaskPriority(*project, *task, *version, *priority)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(result))
}
