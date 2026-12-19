package main

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/nativecontrol"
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
	f.BoolVar(&input.OpenEnded, "open-ended", false, "inherit the rejected open-ended capture scope without predicting repair bytes")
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
	if input.OpenEnded && binding.Manifest.Profile != "disposable" {
		return errors.New("open-ended repair requires an installed disposable project")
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

func runCloseCaptureRepair(args []string) error {
	f := flag.NewFlagSet("task close-capture-repair", flag.ContinueOnError)
	var input store.CaptureRepairCloseoutInput
	f.StringVar(&input.TaskID, "task", "", "authorized repair task")
	f.StringVar(&input.WorkspaceID, "workspace", "", "exact repaired capture workspace")
	f.IntVar(&input.ExpectedVersion, "expected-version", 0, "current repair task version")
	f.StringVar(&input.Revision, "revision", "", "exact reviewed repair revision")
	f.IntVar(&input.FindingVersion, "finding-version", 0, "current finding version")
	f.BoolVar(&input.RebindDependents, "rebind-dependents", false, "authorize pending dependents to use the accepted repair and review")
	f.StringVar(&input.RequiredIntegrationTarget, "require-integration-target", "", "require the rebound validator to use the exact accepted integration on this delegated target")
	root := f.String("project-root", "", "installed project root")
	confirm := f.Bool("confirm", false, "operator confirms closeout of the original failed work")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*confirm || f.NArg() != 0 || *root == "" {
		return errors.New("capture repair closeout requires the installed project and operator confirmation")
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
	var result store.CaptureRepairCloseout
	err = db.WithDispatchLock(func() error {
		current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
		if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != binding.Manifest.ProjectID {
			return errors.New("repair closeout lost the installed project binding")
		}
		grant, err := db.CoordinatorGrant(binding.Manifest.ProjectID)
		if err != nil {
			return err
		}
		if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
			return errors.New("repair closeout lost the installed coordinator enrollment")
		}
		g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}
		return withIntegrationGitConfig(g, func() error {
			result, err = db.CloseCaptureRepairWithLockHeld(grant, input, func(w store.Workspace, c store.WorkspaceArtifactCapture) (store.CommittedArtifactObservation, error) {
				if !sameArtifactPath(w.Repository, g.root) {
					return store.CommittedArtifactObservation{}, errors.New("repair capture is outside the installed repository")
				}
				if c.ScopeJSON != "" {
					// Ref verification follows immutable-object measurement for open-ended closeout.
					if err := g.verifyCapturedWorkspaceCandidate(w.BaseRevision, c); err != nil {
						return store.CommittedArtifactObservation{}, err
					}
				} else if err := verifyPreservedCleanupArtifact(g, w, c); err != nil {
					return store.CommittedArtifactObservation{}, err
				}
				return g.observeIntegratedCapture(c.Revision, c)
			}, func(old store.FreshRecoveryTarget) error {
				validateReload := func() error {
					if old.Role == core.RoleReviewer {
						return activation.ValidateSnapshotReviewerRoute(binding.Manifest, old.Workspace, old.Profile)
					}
					return activation.ValidateManagedWriterReload(binding.Manifest, old.Workspace, old.Profile)
				}
				if old.Role == core.RoleReviewer {
					err = validateReload()
				} else {
					err = activation.ValidateManagedWriterRoute(binding.Manifest, old.Workspace, old.Profile)
				}
				if err != nil {
					return err
				}
				var observed nativecontrol.Inspection
				recheck := func() error {
					var err error
					observed, err = nativecontrol.RecheckTerminalManagedWorker(context.Background(), grant.NativeSocket,
						old.Workspace.Directory, old.Profile, old.Assignment.SessionID, old.StartedTurnID, validateReload)
					return err
				}
				if old.Role == core.RoleReviewer {
					err = nativecontrol.WithDirectoryIdentity(old.Workspace.Directory, old.Workspace.AdminID, recheck)
				} else {
					err = recheck()
				}
				if err != nil {
					return err
				}
				if observed.State != nativecontrol.Observed || observed.Goal != nil || observed.Turn == nil ||
					observed.Turn.ID != old.StartedTurnID || observed.Turn.Status == "inProgress" {
					reason := observed.Reason
					if reason == "" {
						reason = "bound_terminal_turn_or_goal_did_not_match"
					}
					return fmt.Errorf("repair closeout requires quiescence on each bound terminal turn: %s turn %s: %s (%s)",
						old.Role, old.StartedTurnID, observed.State, reason)
				}
				return nil
			}, func(source, corrected store.WorkspaceArtifactCapture, finish func(func() error) (store.CaptureRepairCloseout, error)) (store.CaptureRepairCloseout, error) {
				return closeOpenEndedRepairWithRefs(g, source, corrected, finish)
			})
			return err
		})
	})
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(result))
	return nil
}

func closeOpenEndedRepairWithRefs(g committedArtifactGit, source, corrected store.WorkspaceArtifactCapture,
	finish func(func() error) (store.CaptureRepairCloseout, error),
) (store.CaptureRepairCloseout, error) {
	var result store.CaptureRepairCloseout
	refs := make([]gitRefExpectation, 0, 2)
	for _, capture := range []store.WorkspaceArtifactCapture{source, corrected} {
		if !workspaceIDPattern.MatchString(capture.WorkspaceID) || capture.Ref != "refs/agent-harness/candidates/"+capture.WorkspaceID ||
			!artifactGitOID.MatchString(capture.Revision) {
			return result, errors.New("repair closeout requires the exact preserved source and corrected refs")
		}
		refs = append(refs, gitRefExpectation{ref: capture.Ref, revision: capture.Revision})
	}
	// Measure the immutable source object before taking the bounded ref locks.
	// Closeout still requires both direct refs to name their exact revisions.
	sourceScope, err := store.ParseOpenEndedGitScope(source.ScopeJSON)
	if err != nil {
		return result, err
	}
	if err := g.verifyCapturedWorkspaceCandidate(sourceScope.BaseRevision, source); err != nil {
		return result, err
	}
	err = holdGitRefExpectations(g, refs, func(confirm func() error) error {
		for _, expected := range refs {
			observed, err := workspaceCandidateRef(g, expected.ref)
			if err != nil || observed != expected.revision {
				return errors.New("repair closeout requires direct refs at the reviewed revisions")
			}
		}
		result, err = finish(confirm)
		return err
	})
	return result, err
}
