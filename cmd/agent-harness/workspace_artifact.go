package main

import (
	"errors"
	"path/filepath"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func prepareWorkspaceArtifact(db *store.Store, m activation.Manifest, git, id, task string, version int, base string) (store.WorkspaceArtifactCapture, error) {
	w, err := db.Workspace(m.ProjectID, id)
	if err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	if w.Strategy != "GIT_WORKTREE" || w.AdminID != w.ID || w.ID != filepath.Base(w.Directory) || base != w.BaseRevision ||
		!sameArtifactPath(w.Repository, m.ProjectRoot) || !nativecontrol.IsDirectLocalDirectory(m.ProjectRoot) {
		return store.WorkspaceArtifactCapture{}, errors.New("capture requires an identified worktree with the exact pinned base")
	}
	g := committedArtifactGit{executable: git, root: m.ProjectRoot}
	capture, reserved, err := db.WorkspaceArtifactCapture(w)
	if err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	ref := "refs/agent-harness/candidates/" + w.ID
	if reserved && (capture.Ref != ref || capture.TaskID != task || capture.TaskVersion != version) {
		return store.WorkspaceArtifactCapture{}, errors.New("workspace is already bound to a different artifact handoff")
	}
	target, targetErr := db.CommittedArtifactTarget(m.ProjectID, task)
	if targetErr != nil {
		if !reserved {
			return store.WorkspaceArtifactCapture{}, targetErr
		}
		accepted, err := db.AcceptedWorkspaceArtifact(w, capture)
		if err != nil || !accepted {
			return store.WorkspaceArtifactCapture{}, errors.New("artifact replay requires the same accepted handoff")
		}
		target.Path, target.ExpectedSHA256 = capture.Path, capture.SHA256
	} else if target.Version != version || target.MissionID != w.MissionID {
		return store.WorkspaceArtifactCapture{}, errors.New("capture requires the current handoff in the workspace mission")
	}
	if reserved && !artifactGitOID.MatchString(capture.Revision) {
		return store.WorkspaceArtifactCapture{}, errors.New("workspace capture revision is invalid")
	}
	observed, err := workspaceCandidateRef(g, ref)
	if err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	if observed == "" {
		if targetErr != nil {
			return store.WorkspaceArtifactCapture{}, errors.New("accepted handoff has no observed preserved artifact ref")
		}
		head, err := g.workspaceGit(66, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil || !artifactGitOID.MatchString(strings.TrimSpace(string(head))) {
			return store.WorkspaceArtifactCapture{}, errors.New("artifact capture requires a resolved primary HEAD")
		}
	}
	if reserved {
		if targetErr == nil && (capture.AssignmentID != target.Assignment.ID || capture.Generation != target.Assignment.Generation ||
			capture.Path != target.Path || capture.SHA256 != target.ExpectedSHA256) {
			return store.WorkspaceArtifactCapture{}, errors.New("workspace is already bound to a different artifact handoff")
		}
		if observed == "" && capture.State == "PRESERVED" {
			return store.WorkspaceArtifactCapture{}, errors.New("preserved artifact reference is missing")
		}
		if _, err := g.verifyArtifactCandidate(target, base, capture.Revision); err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		if capture.State == "PRESERVED" && observed == capture.Revision {
			return capture, nil
		}
	} else {
		if err := db.CheckNewWorkspaceArtifactCapture(w, target); err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		if observed != "" {
			return store.WorkspaceArtifactCapture{}, errors.New("candidate ref already exists without an artifact capture")
		}
		if !safeWorkspaceParent(m, filepath.Dir(w.Directory)) {
			return store.WorkspaceArtifactCapture{}, errors.New("capture requires a direct, separate workspace parent")
		}
		reg, found, err := g.workspaceRegistration(w.Directory)
		if err != nil || !found || !reg.Detached || reg.Head != base || reg.Lock != workspaceLock(w) {
			return store.WorkspaceArtifactCapture{}, errors.New("capture requires the exact locked worktree at its pinned base")
		}
		admin, err := verifiedWorkspaceAdmin(g, w)
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		owner, err := directGitPointer(filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner"))
		if err != nil || owner != workspaceLock(w) {
			return store.WorkspaceArtifactCapture{}, errors.New("workspace ownership marker could not be confirmed")
		}
		artifact, err := g.buildArtifactCandidate(target, w.Directory, base, m.StateRoot)
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		capture, err = db.ReserveWorkspaceArtifactCapture(w, target, artifact.Revision)
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
	}
	if observed == "" {
		if current, err := db.CommittedArtifactTarget(m.ProjectID, task); err != nil || current != target {
			return store.WorkspaceArtifactCapture{}, errors.New("artifact handoff changed before publishing its reserved local ref")
		}
		_, _ = g.workspaceGit(4096, "update-ref", "--no-deref", ref, capture.Revision, strings.Repeat("0", len(base)))
		observed, err = workspaceCandidateRef(g, ref)
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
	}
	if observed != capture.Revision {
		return store.WorkspaceArtifactCapture{}, errors.New("artifact capture reference could not be confirmed")
	}
	if err := db.ConfirmWorkspaceArtifactCapture(w, capture); err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	capture.State = "PRESERVED"
	return capture, nil
}
