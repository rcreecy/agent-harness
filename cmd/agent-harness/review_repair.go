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

func runReviewRepair(args []string) error {
	f := flag.NewFlagSet("task repair-review", flag.ContinueOnError)
	var input store.ReviewRepairInput
	f.StringVar(&input.TaskID, "task", "", "reviewed task ID")
	f.IntVar(&input.ExpectedVersion, "expected-version", 0, "task version at review")
	f.StringVar(&input.EvidenceID, "evidence", "", "exact submitted text evidence ID")
	f.StringVar(&input.SHA256, "review-sha256", "", "rejected artifact SHA-256")
	f.StringVar(&input.Revision, "revision", "", "reviewed commit ID")
	f.StringVar(&input.Reviewer, "reviewer", "", "distinct enrolled reviewer")
	f.StringVar(&input.Reason, "reason", "", "required repair for the next attempt")
	f.StringVar(&input.ReservationID, "reservation", "", "assigned worker's native reviewer reservation ID")
	root := f.String("project-root", "", "installed project root")
	git := f.String("git", "", "absolute approved Git executable")
	confirm := f.Bool("confirm", false, "operator rejects the exact artifact and authorizes one new attempt")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*confirm || f.NArg() != 0 || *root == "" || *git == "" {
		return errors.New("review repair requires installed project root, approved Git executable and operator confirmation")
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
	var repair store.ReviewRepair
	err = db.WithDispatchLock(func() error {
		current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != binding.Manifest.ProjectID {
			return errors.New("review repair lost the installed project binding")
		}
		grant, err := db.CoordinatorGrant(current.Manifest.ProjectID)
		if err != nil {
			return err
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("review repair lost the installed coordinator enrollment")
		}
		observe := func(worker store.NativeWorkerReservation) (string, error) {
			observed, err := nativecontrol.InspectQuiescentWorker(context.Background(), grant.NativeSocket,
				current.Manifest.ProjectRoot, worker.NativeSessionID)
			if err != nil {
				return "", err
			}
			if observed.State != nativecontrol.Observed || observed.Turn == nil || observed.Turn.Status != "completed" {
				return "", fmt.Errorf("review repair requires a quiescent reviewer with a completed turn (%s)", observed.Reason)
			}
			return observed.Turn.ID, nil
		}
		repair, err = db.AuthorizeReviewRepairWithLockHeld(grant, input, observe,
			func() error { return confirmReviewRevision(*git, current.Manifest.ProjectRoot, input.Revision) })
		return err
	})
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(repair))
	return nil
}
