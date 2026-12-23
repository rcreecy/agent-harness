package main

import (
	"bytes"
	"errors"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

// Recover only an exact earlier promotion followed by one accepted, unchanged
// known-answer successor. Normal coordinator acceptance still requires the live tip.
func recoverPromotedAcceptance(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	id, revision, successorID, successorRevision string) (store.IntegrationAcceptance, error) {
	if err := checkLocalOpenEndedPromotionBinding(binding, grant); err != nil {
		return store.IntegrationAcceptance{}, err
	}
	c, _, err := db.CoordinatorIntegrationAcceptance(grant, id, revision)
	if err != nil {
		return store.IntegrationAcceptance{}, err
	}
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}
	var result store.IntegrationAcceptance
	err = db.WithIntegrationTargetLock(c.ProjectID, c.TargetRef, func() error {
		return db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
			current, _, err := db.CoordinatorIntegrationAcceptance(grant, id, revision)
			if err != nil || current != c {
				return errors.New("original promotion changed before recovery")
			}
			successor, accepted, err := db.CoordinatorIntegrationAcceptance(grant, successorID, successorRevision)
			if err != nil || accepted.CandidateID != successorID || successor.TargetRevision != c.Revision ||
				successor.Revision == c.Revision || successor.RightWorkspace != "" {
				return errors.New("recovery requires an accepted direct single-input successor promotion")
			}
			parents, err := g.workspaceGit(1024, "rev-list", "--parents", "-n", "1", successor.Revision)
			if err != nil || strings.TrimSpace(string(parents)) != successor.Revision+" "+c.Revision+" "+successor.LeftRevision {
				return errors.New("successor is not the exact direct integration of the original promotion")
			}
			inputs, err := db.CoordinatorIntegratedArtifactInputs(grant, c)
			if err != nil {
				return err
			}
			refs := []gitRefExpectation{{ref: c.TargetRef, revision: successor.Revision}, {ref: c.Ref(), revision: c.Revision},
				{ref: successor.Ref(), revision: successor.Revision}}
			var observations [2]store.CommittedArtifactObservation
			for i, capture := range inputs {
				if capture.ScopeJSON != "" || capture.Ref != "refs/agent-harness/candidates/"+capture.WorkspaceID {
					return errors.New("recovery requires exact known-answer source captures")
				}
				if err := g.verifyCapturedWorkspaceCandidate(c.TargetRevision, capture); err != nil {
					return err
				}
				observations[i], err = g.observe(c.Revision, capture.Path)
				if err != nil || observations[i].SHA256 != capture.SHA256 {
					return errors.New("original promotion differs from the accepted capture")
				}
				before, err := g.read(1024, "ls-tree", "-z", "-l", "--full-tree", c.Revision, "--", capture.Path)
				if err != nil {
					return err
				}
				after, err := g.read(1024, "ls-tree", "-z", "-l", "--full-tree", successor.Revision, "--", capture.Path)
				if err != nil || !bytes.Equal(before, after) {
					return errors.New("accepted successor changed an original captured path or mode")
				}
				refs = append(refs, gitRefExpectation{ref: capture.Ref, revision: capture.Revision})
			}
			return holdGitRefExpectations(g, refs, func(stillHeld func() error) error {
				result, err = db.RecoverPromotedArtifactAcceptance(grant, c, successor, observations, func() error {
					if err := checkLocalOpenEndedPromotionBinding(binding, grant); err != nil {
						return err
					}
					return stillHeld()
				})
				return err
			})
		})
	})
	return result, err
}
