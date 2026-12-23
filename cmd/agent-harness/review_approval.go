package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func runReviewApproval() error {
	f := flag.NewFlagSet("task approve-review", flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	task := f.String("task", "", "reviewed task ID")
	version := f.Int("expected-version", 0, "task version at review")
	evidence := f.String("evidence", "", "current task gate evidence ID")
	reviewer := f.String("reviewer", "", "distinct enrolled reviewer session")
	revision := f.String("revision", "", "reviewed commit ID")
	file := f.String("review-file", "", "artifact path relative to the installed artifact root")
	submitted := f.Bool("submitted-artifact", false, "use the exact text submitted with the specified native handoff evidence")
	digest := f.String("review-sha256", "", "reviewed artifact SHA-256")
	explanation := f.String("explanation", "", "operator observation of the review provenance")
	git := f.String("git", "", "absolute approved Git executable")
	confirm := f.Bool("confirm", false, "operator confirms the specified review and artifact")
	share := f.Bool("share-with-dependents", false, "release this exact accepted text artifact to direct dependent assignments in this mission")
	shareDeliverable := f.Bool("share-deliverable-with-dependents", false, "release the exact preserved directory file to direct dependent assignments in this mission")
	continueWork := f.Bool("continue", false, "fill capacity through the current managed native dispatch grant after recording approval")
	var passedGitChecks []string
	f.Func("passed-git-check", "attest one independently verified behavioral check for an open-ended capture, repeatable", func(id string) error {
		if len(passedGitChecks) >= 8 {
			return errors.New("too many behavioral check attestations")
		}
		passedGitChecks = append(passedGitChecks, id)
		return nil
	})
	if err := f.Parse(os.Args[3:]); err != nil {
		return err
	}
	if !*confirm || *task == "" || *version < 1 || *evidence == "" || *reviewer == "" || (*file != "") == *submitted || *digest == "" || *explanation == "" {
		return errors.New("review approval requires task, version, evidence, reviewer, artifact, digest, explanation and confirmation")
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
	project := binding.Manifest.ProjectID
	status, err := db.StatusForProject(*task, project)
	if err != nil {
		return err
	}
	if status["version"] != *version || status["required_gate"] != store.IndependentReviewGate {
		return errors.New("task version or review gate changed")
	}
	artifactID := *evidence
	if !*submitted {
		artifacts, err := binding.ReviewArtifactRoot()
		if err != nil {
			return err
		}
		if *share {
			if err := store.VerifyShareableReviewText(artifacts, *file, *digest); err != nil {
				return err
			}
		}
		artifact, err := db.RegisterReviewedArtifact(project, *task, artifacts, *file, *digest)
		if err != nil {
			return err
		}
		artifactID, _ = artifact["artifact_id"].(string)
	}
	review := store.ReviewAttestation{Revision: *revision, ArtifactID: artifactID, ReviewerSessionID: *reviewer, Explanation: *explanation,
		ShareWithDependents: *share, ShareDeliverable: *shareDeliverable, UseSubmittedArtifact: *submitted, PassedGitChecks: passedGitChecks}
	snapshot, pinned, err := db.ReviewHandoffSnapshot(project, *task, *version)
	if err != nil {
		return err
	}
	confirmRevision := func() error { return confirmReviewRevision(*git, binding.Manifest.ProjectRoot, *revision) }
	if pinned {
		confirmRevision = func() error {
			return snapshotRevisionVerifier(binding.Manifest.ProjectRoot, *git)(snapshot)
		}
	}
	result := map[string]any{"ok": true, "task_id": *task, "state": "ACCEPTED", "revision": *revision, "assurance": store.OperatorAttestedAssurance}
	if !*continueWork {
		if err := db.AcceptReviewed(project, *task, *version, *evidence, *digest, review, confirmRevision); err != nil {
			return err
		}
	} else {
		grant, err := db.CoordinatorGrant(project)
		if err != nil {
			return err
		}
		if err := db.WithDispatchLock(func() error {
			current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
			if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
				return errors.New("review approval lost the installed project binding")
			}
			if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
				return errors.New("review approval lost the installed coordinator enrollment")
			}
			binding = current
			return db.AcceptReviewedForContinuation(grant, *task, *version, *evidence, *digest, review, confirmRevision)
		}); err != nil {
			return err
		}
		result["continuation_request_id"] = store.ReviewCapacityRequestID(*evidence)
		result["evidence_id"] = *evidence
		batch, err := activation.FillApprovedReviewCapacity(binding, grant, *evidence,
			snapshotRevisionVerifier(binding.Manifest.ProjectRoot, grant.ArtifactGitExecutable))
		if err != nil {
			result["continuation_status"] = "UNCONFIRMED"
		} else {
			result["continuation_status"] = "RECORDED"
			result["capacity_batch"] = batch
		}
	}
	fmt.Println(store.Marshal(result))
	return nil
}

func confirmReviewRevision(git, root, expected string) error {
	if err := nativecontrol.ValidateExecutable(git); err != nil {
		return err
	}
	if len(expected) != 40 && len(expected) != 64 {
		return errors.New("review approval requires the exact reviewed commit ID")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, git, "-C", root, "rev-parse", "--verify", "HEAD^{commit}")
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(entry), "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	output, readErr := io.ReadAll(io.LimitReader(stdout, 128))
	_ = stdout.Close()
	if err := cmd.Wait(); err != nil || readErr != nil || strings.TrimSpace(string(output)) != expected {
		return errors.New("reviewed revision differs from the registered project's Git HEAD")
	}
	return nil
}
