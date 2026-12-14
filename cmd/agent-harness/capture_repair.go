package main

import (
	"errors"
	"flag"
	"fmt"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

func runAuthorizeCaptureRepair(args []string) error {
	f := flag.NewFlagSet("task authorize-capture-repair", flag.ContinueOnError)
	var input store.CaptureRepairInput
	f.StringVar(&input.ReservationID, "reservation", "", "settled snapshot reviewer reservation")
	f.StringVar(&input.EvidenceID, "evidence", "", "failed review report evidence ID")
	f.IntVar(&input.ExpectedVersion, "expected-version", 0, "current review task version")
	f.StringVar(&input.Revision, "revision", "", "exact rejected capture revision")
	f.StringVar(&input.ReportSHA256, "review-sha256", "", "failed review report digest")
	f.StringVar(&input.ExpectedSHA256, "repaired-sha256", "", "expected repaired file digest")
	f.StringVar(&input.Reason, "reason", "", "operator-confirmed defect and bounded repair instruction")
	root := f.String("project-root", "", "installed project root")
	confirm := f.Bool("confirm", false, "operator confirms the blocking finding and one fresh repair")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*confirm || f.NArg() != 0 || *root == "" {
		return errors.New("capture repair requires the installed project and operator confirmation")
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
	var repair store.CaptureRepair
	err = db.WithDispatchLock(func() error {
		current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != binding.Manifest.ProjectID {
			return errors.New("capture repair lost the installed project binding")
		}
		grant, err := db.CoordinatorGrant(binding.Manifest.ProjectID)
		if err != nil {
			return err
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("capture repair lost the installed coordinator enrollment")
		}
		repair, err = db.AuthorizeCaptureRepairWithLockHeld(grant, input, func(w store.Workspace, capture store.WorkspaceArtifactCapture) error {
			return verifyCaptureRepairSource(grant.ArtifactGitExecutable, binding.Manifest.ProjectRoot, w, capture)
		})
		return err
	})
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(repair))
	return nil
}

func verifyCaptureRepairSource(git, root string, w store.Workspace, capture store.WorkspaceArtifactCapture) error {
	if !sameArtifactPath(w.Repository, root) {
		return errors.New("the rejected capture is outside the installed repository")
	}
	g := committedArtifactGit{executable: git, root: root}
	return withIntegrationGitConfig(g, func() error {
		return verifyPreservedCleanupArtifact(g, w, capture)
	})
}
