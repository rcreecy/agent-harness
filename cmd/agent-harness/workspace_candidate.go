package main

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func preserveWorkspaceCandidate(db *store.Store, g committedArtifactGit, m activation.Manifest, w store.Workspace, revision string) (store.WorkspaceCandidate, error) {
	if !nativecontrol.IsDirectLocalDirectory(g.root) || w.AdminID != w.ID ||
		revision == w.BaseRevision || len(revision) != len(w.BaseRevision) {
		return store.WorkspaceCandidate{}, errors.New("candidate requires an identified workspace and changed revision")
	}
	if _, captured, err := db.WorkspaceArtifactCapture(w); err != nil || captured {
		return store.WorkspaceCandidate{}, errors.New("use the exact artifact handoff to reconcile a workspace capture")
	}
	ref := "refs/agent-harness/candidates/" + w.ID
	record, reserved, err := db.WorkspaceCandidate(w)
	if err != nil {
		return store.WorkspaceCandidate{}, err
	}
	if reserved && (record.Revision != revision || record.Ref != ref) {
		return store.WorkspaceCandidate{}, errors.New("workspace candidate is already reserved for a different revision")
	}
	// An existing direct ref can recover the durable result after a lost
	// response. This still requires a matching reservation and workspace scope.
	existing, err := workspaceCandidateRef(g, ref)
	if err != nil {
		return store.WorkspaceCandidate{}, err
	}
	if existing != "" && existing != revision {
		return store.WorkspaceCandidate{}, errors.New("candidate ref already points to a different object")
	}
	if existing != "" && !reserved {
		return store.WorkspaceCandidate{}, errors.New("candidate ref exists without a Harness reservation")
	}
	validCommit, err := g.workspaceGit(66, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil || strings.TrimSpace(string(validCommit)) != revision {
		return store.WorkspaceCandidate{}, errors.New("candidate is not an exact local commit")
	}
	if existing == "" {
		if reserved && record.State == "PRESERVED" {
			return store.WorkspaceCandidate{}, errors.New("previously confirmed candidate ref is missing")
		}
		head, err := g.workspaceGit(66, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil || !artifactGitOID.MatchString(strings.TrimSpace(string(head))) {
			return store.WorkspaceCandidate{}, errors.New("candidate creation requires a resolved primary HEAD")
		}
		if !safeWorkspaceParent(m, filepath.Dir(w.Directory)) {
			return store.WorkspaceCandidate{}, errors.New("candidate creation requires the direct workspace parent")
		}
		reg, found, err := g.workspaceRegistration(w.Directory)
		if err != nil || !found || !reg.Detached || reg.Head != revision || reg.Lock != workspaceLock(w) {
			return store.WorkspaceCandidate{}, errors.New("detached workspace does not match the exact candidate")
		}
		admin, err := verifiedWorkspaceAdmin(g, w)
		if err != nil {
			return store.WorkspaceCandidate{}, err
		}
		owner, err := directGitPointer(filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner"))
		if err != nil || owner != workspaceLock(w) {
			return store.WorkspaceCandidate{}, errors.New("candidate workspace ownership could not be confirmed")
		}
	}
	if _, err := g.workspaceGit(0, "merge-base", "--is-ancestor", w.BaseRevision, revision); err != nil {
		return store.WorkspaceCandidate{}, errors.New("candidate revision does not descend from the workspace base")
	}
	if !reserved {
		record, err = db.ReserveWorkspaceCandidate(w, revision)
		if err != nil {
			return store.WorkspaceCandidate{}, err
		}
	}
	if existing == "" {
		_, _ = g.workspaceGit(4096, "update-ref", "--no-deref", ref, revision, strings.Repeat("0", len(revision)))
	}
	observed, err := workspaceCandidateRef(g, ref)
	if err != nil || observed != revision {
		return store.WorkspaceCandidate{}, errors.New("candidate preservation outcome is unconfirmed")
	}
	return db.ConfirmWorkspaceCandidate(w, record)
}

func workspaceCandidateRef(g committedArtifactGit, ref string) (string, error) {
	if _, err := g.workspaceGit(4096, "show-ref", "--exists", ref); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 {
			return "", nil
		}
		return "", errors.New("exact candidate reference existence could not be checked")
	}
	out, err := g.workspaceGit(8192, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", ref)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(out))
	if len(fields) != 2 || fields[0] != ref || !artifactGitOID.MatchString(fields[1]) {
		return "", errors.New("candidate reference is indirect or ambiguous")
	}
	return fields[1], nil
}
