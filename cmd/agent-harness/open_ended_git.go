package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

// The complete stopped worktree inventory, including ignored files, must match the candidate.
func (g committedArtifactGit) buildOpenEndedGitCandidate(scope store.OpenEndedGitScope, w store.Workspace, stateRoot string) (store.OpenEndedGitMeasurement, error) {
	if err := scope.Validate(); err != nil {
		return store.OpenEndedGitMeasurement{}, err
	}
	if w.BaseRevision != scope.BaseRevision {
		return store.OpenEndedGitMeasurement{}, errors.New("candidate worktree does not match the authorized base")
	}
	head, err := g.scopedGit(w.Directory, "", w.AdminID, nil, 66, "rev-parse", "--verify", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != scope.BaseRevision {
		return store.OpenEndedGitMeasurement{}, errors.New("open-ended Git v1 requires the original detached base")
	}
	if _, err := g.scopedGit(w.Directory, "", w.AdminID, nil, 0, "diff-index", "--quiet", "--no-ext-diff", "--no-textconv", "--cached", scope.BaseRevision, "--"); err != nil {
		return store.OpenEndedGitMeasurement{}, errors.New("open-ended Git v1 requires a clean index")
	}
	var files []artifactCandidateFile
	var total int64
	for _, entry := range scope.Paths {
		mode, err := g.artifactFileMode(scope.BaseRevision, entry.Path)
		if err != nil || (mode != "" && mode != entry.Mode) {
			return store.OpenEndedGitMeasurement{}, errors.New("open-ended Git cannot change the pinned mode of an existing file")
		}
		if _, err := os.Lstat(filepath.Join(w.Directory, filepath.FromSlash(entry.Path))); errors.Is(err, os.ErrNotExist) && mode == "" {
			continue
		}
		content, err := readArtifactCandidate(w.Directory, entry.Path)
		if err != nil {
			return store.OpenEndedGitMeasurement{}, err
		}
		if mode != "" {
			base, err := g.readArtifactBlob(scope.BaseRevision, entry.Path, store.MaxArtifactBytes)
			if err != nil {
				return store.OpenEndedGitMeasurement{}, err
			}
			if bytes.Equal(base, content) {
				continue
			}
		}
		total += int64(len(content))
		if total > scope.MaxBytes || len(files) >= scope.MaxFiles {
			return store.OpenEndedGitMeasurement{}, errors.New("open-ended Git change budget exceeded")
		}
		files = append(files, artifactCandidateFile{Path: entry.Path, Mode: entry.Mode, Content: content})
	}
	if len(files) == 0 {
		return store.OpenEndedGitMeasurement{}, errors.New("candidate does not contain an authorized change")
	}
	revision, err := g.buildGitCandidate(scope.BaseRevision, stateRoot, files)
	if err != nil {
		return store.OpenEndedGitMeasurement{}, err
	}
	state, err := compareWorkspaceFiles(g, w, revision, true)
	if err != nil || state != "ELIGIBLE" {
		return store.OpenEndedGitMeasurement{}, fmt.Errorf("worktree differs from its authorized candidate inventory: %s (%v)", state, err)
	}
	return g.measureOpenEndedCandidate(scope, revision)
}

func (g committedArtifactGit) measureOpenEndedCandidate(scope store.OpenEndedGitScope, revision string) (store.OpenEndedGitMeasurement, error) {
	if err := scope.Validate(); err != nil {
		return store.OpenEndedGitMeasurement{}, err
	}
	if !artifactGitOID.MatchString(revision) || len(revision) != len(scope.BaseRevision) {
		return store.OpenEndedGitMeasurement{}, errors.New("open-ended Git measurement requires an exact candidate revision")
	}
	commit, err := g.read(16384, "cat-file", "commit", revision)
	header, _, ok := bytes.Cut(commit, []byte("\n\n"))
	var parents []string
	for _, line := range strings.Split(string(header), "\n") {
		if parent, found := strings.CutPrefix(line, "parent "); found {
			parents = append(parents, parent)
		}
	}
	if err != nil || !ok || len(parents) != 1 || parents[0] != scope.BaseRevision {
		return store.OpenEndedGitMeasurement{}, errors.New("candidate parent differs from the authorized base")
	}
	diff, err := g.read(8192, "diff-tree", "--no-commit-id", "--no-renames", "--no-ext-diff", "--no-textconv", "--name-only", "-r", "-z", scope.BaseRevision, revision)
	if err != nil || len(diff) == 0 || diff[len(diff)-1] != 0 {
		return store.OpenEndedGitMeasurement{}, errors.New("candidate has no complete bounded list of changed paths")
	}
	paths := strings.Split(string(diff[:len(diff)-1]), "\x00")
	if len(paths) > scope.MaxFiles {
		return store.OpenEndedGitMeasurement{}, errors.New("candidate exceeds the authorized path count")
	}
	slices.Sort(paths)
	measurement := store.OpenEndedGitMeasurement{
		Version: scope.Version, BaseRevision: scope.BaseRevision, Revision: revision,
		ScopeSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(store.Marshal(scope)))),
	}
	var total int64
	for _, path := range paths {
		i := slices.IndexFunc(scope.Paths, func(entry store.OpenEndedGitPath) bool { return entry.Path == path })
		if i < 0 {
			return store.OpenEndedGitMeasurement{}, errors.New("candidate changed a path outside its authorized scope")
		}
		baseMode, err := g.artifactFileMode(scope.BaseRevision, path)
		if err != nil || (baseMode != "" && baseMode != scope.Paths[i].Mode) {
			return store.OpenEndedGitMeasurement{}, errors.New("candidate cannot replace a different base file mode")
		}
		mode := scope.Paths[i].Mode
		content, err := g.readArtifactBlobWithMode(revision, path, scope.MaxBytes-total, mode)
		if err != nil {
			return store.OpenEndedGitMeasurement{}, err
		}
		total += int64(len(content))
		measurement.Files = append(measurement.Files, store.OpenEndedGitMeasuredFile{
			Path: path, Mode: mode, Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
		})
	}
	return measurement, nil
}

func (g committedArtifactGit) verifyCapturedWorkspaceCandidate(base string, capture store.WorkspaceArtifactCapture) error {
	if capture.ScopeJSON == "" {
		_, err := g.verifyArtifactCandidate(store.CommittedArtifactVerificationTarget{Path: capture.Path, ExpectedSHA256: capture.SHA256}, base, capture.Revision)
		return err
	}
	scope, err := store.ParseOpenEndedGitScope(capture.ScopeJSON)
	if err != nil || scope.BaseRevision != base {
		return errors.New("captured open-ended scope no longer matches the approved base")
	}
	recorded, err := capture.OpenEndedMeasurement()
	if err != nil {
		return err
	}
	observed, err := g.measureOpenEndedCandidate(scope, capture.Revision)
	if err != nil || store.Marshal(observed) != store.Marshal(recorded) {
		return errors.New("captured candidate no longer matches the independently measured file identities")
	}
	return nil
}

func verifyOpenEndedGitAcceptance(db *store.Store, g committedArtifactGit, grant store.CoordinatorGrant,
	target store.CommittedArtifactVerificationTarget, version int, revision string, continuation bool) (map[string]any, error) {
	if target.Version != version || !artifactGitOID.MatchString(revision) {
		return nil, errors.New("open-ended Git acceptance requires the exact handoff version and candidate revision")
	}
	w, capture, err := db.CoordinatorOpenEndedCapture(grant, target)
	if err != nil {
		return nil, err
	}
	if revision != capture.Revision || capture.Ref != "refs/agent-harness/candidates/"+w.ID || !sameArtifactPath(w.Repository, g.root) {
		return nil, errors.New("open-ended Git acceptance requires the original preserved ref and revision")
	}
	var evidence string
	err = holdVerifiedGitRefs(g, []string{capture.Ref}, revision, func(stillHeld func() error) error {
		if err := g.verifyCapturedWorkspaceCandidate(w.BaseRevision, capture); err != nil {
			return err
		}
		measurement, err := capture.OpenEndedMeasurement()
		if err != nil {
			return err
		}
		evidence, err = db.AcceptCoordinatorOpenEndedCapture(grant, target, measurement, stillHeld, continuation)
		return err
	})
	if err != nil {
		return nil, err
	}
	return openEndedAcceptanceResult(capture, evidence), nil
}

func openEndedAcceptanceResult(capture store.WorkspaceArtifactCapture, evidence string) map[string]any {
	return map[string]any{"ok": true, "task_id": capture.TaskID, "state": "ACCEPTED", "evidence_id": evidence,
		"revision": capture.Revision, "sha256": capture.SHA256, "assurance": "OBSERVED"}
}

func replayOpenEndedGitAcceptance(db *store.Store, g committedArtifactGit, grant store.CoordinatorGrant,
	task string, version int, revision string,
) (map[string]any, error) {
	w, capture, evidence, err := db.CoordinatorOpenEndedAcceptanceReplay(grant, task, version, revision)
	if err != nil || evidence == "" {
		return nil, err
	}
	if !workspaceIDPattern.MatchString(w.ID) || capture.Ref != "refs/agent-harness/candidates/"+w.ID ||
		!artifactGitOID.MatchString(revision) || !sameArtifactPath(w.Repository, g.root) {
		return nil, errors.New("open-ended Git acceptance replay requires the original preserved ref and installed repository")
	}
	err = holdVerifiedGitRefs(g, []string{capture.Ref}, revision, func(stillHeld func() error) error {
		if err := g.verifyCapturedWorkspaceCandidate(w.BaseRevision, capture); err != nil {
			return err
		}
		current, proof, selected, err := db.CoordinatorOpenEndedAcceptanceReplay(grant, task, version, revision)
		if err != nil || current.Repository != w.Repository || current.BaseRevision != w.BaseRevision || proof != capture || selected != evidence {
			return errors.New("open-ended Git acceptance binding changed during replay")
		}
		return stillHeld()
	})
	if err != nil {
		return nil, err
	}
	return openEndedAcceptanceResult(capture, evidence), nil
}

func (g committedArtifactGit) observeIntegratedCapture(revision string, capture store.WorkspaceArtifactCapture) (store.CommittedArtifactObservation, error) {
	if capture.ScopeJSON == "" {
		return g.observe(revision, capture.Path)
	}
	measurement, err := capture.OpenEndedMeasurement()
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	var total int64
	for _, file := range measurement.Files {
		body, err := g.readArtifactBlobWithMode(revision, file.Path, file.Size, file.Mode)
		if err != nil || int64(len(body)) != file.Size || fmt.Sprintf("%x", sha256.Sum256(body)) != file.SHA256 {
			return store.CommittedArtifactObservation{}, errors.New("combined revision changed independently measured file bytes")
		}
		total += file.Size
	}
	return store.CommittedArtifactObservation{Revision: revision, SHA256: capture.SHA256, Size: total}, nil
}

func beginOpenEndedGitPromotion(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate,
	binding activation.CoordinatorBinding, passedChecks []string,
) (store.IntegrationCandidate, error) {
	if binding.Manifest.Profile != "disposable" {
		return store.IntegrationCandidate{}, errors.New("open-ended Git promotion requires a disposable project")
	}
	grant, err := db.CoordinatorGrant(c.ProjectID)
	if err != nil {
		return store.IntegrationCandidate{}, err
	}
	if err := checkLocalOpenEndedPromotionBinding(binding, grant); err != nil {
		return store.IntegrationCandidate{}, err
	}
	if err := db.ValidateIntegrationPreparation(grant, c); err != nil {
		return store.IntegrationCandidate{}, err
	}
	if !sameArtifactPath(grant.ArtifactGitExecutable, g.executable) {
		return store.IntegrationCandidate{}, errors.New("open-ended Git promotion requires its granted Git executable")
	}
	captures := make([]store.WorkspaceArtifactCapture, 0, 2)
	refs := []gitRefExpectation{{ref: c.Ref(), revision: c.Revision}, {ref: c.TargetRef, revision: c.TargetRevision}}
	for _, input := range []struct{ workspace, revision string }{
		{c.LeftWorkspace, c.LeftRevision}, {c.RightWorkspace, c.RightRevision},
	} {
		if input.workspace == "" {
			continue
		}
		w, err := db.Workspace(c.ProjectID, input.workspace)
		if err != nil || w.MissionID != c.MissionID || !sameArtifactPath(w.Repository, g.root) {
			return store.IntegrationCandidate{}, errors.New("open-ended Git promotion requires its granted repository")
		}
		capture, found, err := db.WorkspaceArtifactCapture(w)
		if err != nil || !found || capture.ScopeJSON == "" || capture.State != "PRESERVED" || capture.Revision != input.revision ||
			capture.Ref != "refs/agent-harness/candidates/"+w.ID {
			return store.IntegrationCandidate{}, errors.New("open-ended Git promotion requires the original preserved manifests")
		}
		if err := g.verifyCapturedWorkspaceCandidate(w.BaseRevision, capture); err != nil {
			return store.IntegrationCandidate{}, err
		}
		captures = append(captures, capture)
		refs = append(refs, gitRefExpectation{ref: capture.Ref, revision: capture.Revision})
	}
	var result store.IntegrationCandidate
	err = holdGitRefExpectations(g, refs, func(confirm func() error) error {
		var combined [2]store.CommittedArtifactObservation
		for i, capture := range captures {
			combined[i], err = g.observeIntegratedCapture(c.Revision, capture)
			if err != nil {
				return err
			}
		}
		peerCaptures, err := db.CoordinatorIntegrationPeerCaptures(grant, c)
		if err != nil {
			return err
		}
		peerObservations := make(map[string]store.CommittedArtifactObservation)
		for _, peer := range peerCaptures {
			observed, err := g.observeIntegratedCapture(c.Revision, peer)
			if err != nil {
				return err
			}
			peerObservations[peer.WorkspaceID] = observed
		}
		if err := checkLocalOpenEndedPromotionBinding(binding, grant); err != nil {
			return err
		}
		if err := confirm(); err != nil {
			return err
		}
		result, err = db.BeginOpenEndedIntegrationPromotion(grant, c, combined, passedChecks, peerObservations)
		return err
	})
	return result, err
}

// Recheck the preserved source and combined refs atomically with the target CAS.
// The earlier verification lock ends before the durable intent can be applied.
func updateOpenEndedIntegrationTarget(g committedArtifactGit, c store.IntegrationCandidate) error {
	if !store.IsIntegrationPreparationRef(c.TargetRef) || !workspaceIDPattern.MatchString(c.ID) ||
		!workspaceIDPattern.MatchString(c.LeftWorkspace) ||
		!artifactGitOID.MatchString(c.Revision) || !artifactGitOID.MatchString(c.LeftRevision) || !artifactGitOID.MatchString(c.TargetRevision) {
		return errors.New("invalid open-ended integration promotion identity")
	}
	refs := []gitRefExpectation{{ref: c.Ref(), revision: c.Revision},
		{ref: "refs/agent-harness/candidates/" + c.LeftWorkspace, revision: c.LeftRevision}}
	if c.RightWorkspace != "" {
		if !workspaceIDPattern.MatchString(c.RightWorkspace) || c.LeftWorkspace == c.RightWorkspace || !artifactGitOID.MatchString(c.RightRevision) {
			return errors.New("invalid second open-ended integration promotion identity")
		}
		refs = append(refs, gitRefExpectation{ref: "refs/agent-harness/candidates/" + c.RightWorkspace, revision: c.RightRevision})
	}
	update := fmt.Sprintf("option no-deref\nupdate %s %s %s\n", c.TargetRef, c.Revision, c.TargetRevision)
	return runGitRefTransaction(g, refs, update, func(confirm func() error) error {
		// Git can compare a symbolic ref's resolved OID even with no-deref.
		// Require each direct ref while the prepared transaction holds its lock.
		for _, expected := range append(refs, gitRefExpectation{ref: c.TargetRef, revision: c.TargetRevision}) {
			observed, err := workspaceCandidateRef(g, expected.ref)
			if err != nil || observed != expected.revision {
				return errors.New("open-ended promotion requires direct refs at the reviewed revisions")
			}
		}
		return confirm()
	})
}

func checkLocalOpenEndedPromotionBinding(binding activation.CoordinatorBinding, grant store.CoordinatorGrant) error {
	current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
	if err != nil || current.Manifest.Profile != "disposable" || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
		return errors.New("open-ended promotion lost the installed disposable project binding")
	}
	session, err := current.ApprovedSession()
	if err != nil || session != grant.SessionID {
		return errors.New("open-ended promotion lost the approved coordinator enrollment")
	}
	return nil
}
