package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"strings"
	"unicode/utf8"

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
	f.StringVar(&input.SnapshotID, "capture-access-retry", "", "original read-only snapshot ID, for one access-only retry of a failed capture review")
	f.BoolVar(&input.FinalAccessRetry, "final-capture-access-retry", false, "explicitly authorize one final same-snapshot review after the original access retry failed")
	supportingFiles := f.String("inspection-files", "", "comma-separated additional exact Git blobs for the final read-only brief")
	root := f.String("project-root", "", "installed project root")
	git := f.String("git", "", "absolute approved Git executable")
	confirm := f.Bool("confirm", false, "operator rejects the exact artifact and authorizes one new attempt")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*confirm || f.NArg() != 0 || *root == "" || *git == "" {
		return errors.New("review repair requires installed project root, approved Git executable and operator confirmation")
	}
	if *supportingFiles != "" && !input.FinalAccessRetry {
		return errors.New("inspection files require final capture access retry")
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
	apply := func() error {
		return db.WithDispatchLock(func() error {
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
			var snapshot store.Workspace
			confirmRevision := func() error { return confirmReviewRevision(*git, current.Manifest.ProjectRoot, input.Revision) }
			if input.SnapshotID != "" {
				if !sameArtifactPath(*git, grant.ArtifactGitExecutable) {
					return errors.New("capture access retry requires the grant-pinned Git executable")
				}
				artifact, err := db.CoordinatorNativeReviewArtifact(grant, input.TaskID, input.EvidenceID)
				if err != nil {
					return err
				}
				if artifact.SnapshotWorkspaceID != input.SnapshotID || artifact.SnapshotRevision != input.Revision || artifact.SnapshotCapture == nil {
					return errors.New("capture access retry requires the exact submitted snapshot review")
				}
				snapshot, err = db.Workspace(grant.ProjectID, input.SnapshotID)
				if err != nil {
					return err
				}
				proof, err := db.CoordinatorCaptureSnapshotSource(grant, snapshot, artifact.SnapshotCapture.SourceWorkspaceID, input.TaskID)
				if err != nil {
					return err
				}
				gitReader := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: current.Manifest.ProjectRoot}
				confirmRevision = func() error {
					if err := activation.ValidateSnapshotReviewerRoute(current.Manifest, snapshot, grant.SnapshotReviewerProfile); err != nil {
						return err
					}
					if _, err := verifyCaptureSnapshotSource(gitReader, proof); err != nil {
						return err
					}
					return snapshotRevisionVerifier(current.Manifest.ProjectRoot, grant.ArtifactGitExecutable)(snapshot)
				}
				contents, err := gitReader.readArtifactBlob(input.Revision, proof.Capture.Path, store.MaxReviewInspectionBytes)
				if err != nil {
					return err
				}
				input.InspectionText = string(contents)
				if input.FinalAccessRetry {
					files := map[string]string{proof.Capture.Path: input.InspectionText}
					if *supportingFiles != "" {
						for _, p := range strings.Split(*supportingFiles, ",") {
							if !fs.ValidPath(p) || strings.ContainsAny(p, ":\\") || p == "." {
								return errors.New("invalid inspection file path")
							}
							body, err := gitReader.readArtifactBlob(input.Revision, p, store.MaxReviewInspectionBytes)
							if err != nil {
								return err
							}
							if !utf8.Valid(body) || strings.ContainsRune(string(body), 0) {
								return errors.New("inspection file must be UTF-8 text")
							}
							files[p] = string(body)
						}
					}
					input.FinalEvidence = store.Marshal(files)
				}
			}
			observe := func(worker store.NativeWorkerReservation) (string, error) {
				var observed nativecontrol.Inspection
				var err error
				if input.SnapshotID == "" {
					observed, err = nativecontrol.InspectQuiescentWorker(context.Background(), grant.NativeSocket, current.Manifest.ProjectRoot, worker.NativeSessionID)
				} else {
					observed, err = nativecontrol.InspectQuiescentManagedWorker(context.Background(), grant.NativeSocket, snapshot.Directory, grant.SnapshotReviewerProfile, worker.NativeSessionID)
					if err == nil && observed.Goal != nil {
						return "", errors.New("capture access retry requires a goal-free native session")
					}
				}
				if err != nil {
					return "", err
				}
				if observed.State != nativecontrol.Observed || observed.Turn == nil || observed.Turn.Status != "completed" {
					return "", fmt.Errorf("review repair requires a quiescent reviewer with a completed turn (%s)", observed.Reason)
				}
				return observed.Turn.ID, nil
			}
			authorize := func() error {
				repair, err = db.AuthorizeReviewRepairWithLockHeld(grant, input, observe, confirmRevision)
				return err
			}
			if input.SnapshotID != "" {
				return nativecontrol.WithDirectoryIdentity(snapshot.Directory, snapshot.AdminID, authorize)
			}
			return authorize()
		})
	}
	if input.SnapshotID == "" {
		err = apply()
	} else {
		if !workspaceIDPattern.MatchString(input.SnapshotID) {
			return errors.New("capture access retry requires a valid snapshot ID")
		}
		err = db.WithWorkspaceLock(input.SnapshotID, apply)
	}
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(repair))
	return nil
}
