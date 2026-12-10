package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

var workspaceIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func runWorkspace(operation string, args []string, output io.Writer) error {
	f := flag.NewFlagSet("workspace "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	git := f.String("git", "", "approved absolute local Git executable")
	parent := f.String("workspace-root", "", "existing dedicated directory outside checkout and Harness state")
	mission := f.String("mission", "", "current mission")
	workstream := f.String("workstream", "", "optional workstream in the mission")
	base := f.String("base", "", "exact local base commit")
	revision := f.String("revision", "", "exact detached candidate commit")
	id := f.String("id", "", "durable workspace identity")
	request := f.String("request-id", "", "stable operator request for repeatable preparation")
	confirm := f.Bool("confirm", false, "authorize the exact workspace operation")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *root == "" {
		return errors.New("workspace operation requires the installed project root")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	var db *store.Store
	if operation == "preview" || operation == "list" {
		db, err = store.OpenReadOnly(binding.Database)
	} else {
		db, err = store.Open(binding.Database)
	}
	if err != nil {
		return err
	}
	defer db.Close()
	m := binding.Manifest
	if operation == "list" {
		items, truncated, err := db.Workspaces(m.ProjectID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, store.Marshal(map[string]any{"workspaces": items, "truncated": truncated}))
		return err
	}
	g := committedArtifactGit{executable: *git, root: m.ProjectRoot}
	var w store.Workspace
	if operation == "prepare" {
		if !*confirm || *id != "" || *request == "" || *mission == "" || !safeWorkspaceParent(m, *parent) {
			return errors.New("workspace preparation requires confirmation, a request ID, active mission and direct, separate workspace root")
		}
		if err := verifyWorkspaceBase(g, *base); err != nil {
			return err
		}
		w, err = db.ReserveWorktree(m.ProjectID, *mission, *workstream, m.ProjectRoot, *parent, *base, *request)
		*id = w.ID
	} else if operation != "preview" && operation != "reconcile" && operation != "retire" && operation != "preserve-candidate" {
		return errors.New("unknown workspace operation")
	} else if operation == "retire" && !*confirm {
		return errors.New("workspace retirement requires confirmation that the exact workspace is in exclusive Harness custody")
	} else if operation == "preserve-candidate" && (!*confirm || !artifactGitOID.MatchString(*revision)) {
		return errors.New("candidate preservation requires exclusive Harness custody confirmation and an exact revision")
	}
	if err != nil {
		return err
	}
	if !workspaceIDPattern.MatchString(*id) {
		return errors.New("workspace requires its exact recorded UUID")
	}
	read := func() error {
		w, err = db.Workspace(m.ProjectID, *id)
		if err != nil {
			return err
		}
		if w.Strategy != "GIT_WORKTREE" || w.ID != filepath.Base(w.Directory) || !sameArtifactPath(m.ProjectRoot, w.Repository) ||
			(operation != "preserve-candidate" && !safeWorkspaceParent(m, filepath.Dir(w.Directory))) {
			return errors.New("workspace is outside its installed project or approved directory boundary")
		}
		return nil
	}
	if operation == "preview" {
		if err := read(); err != nil {
			return err
		}
		disposition, err := previewWorkspaceCleanup(db, g, w)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, store.Marshal(map[string]any{"workspace": w, "cleanup": disposition}))
		return err
	}
	var candidate store.WorkspaceCandidate
	err = db.WithWorkspaceLock(*id, func() error {
		if err := read(); err != nil {
			return err
		}
		switch {
		case operation == "preserve-candidate":
			candidate, err = preserveWorkspaceCandidate(db, g, m, w, *revision)
		case operation == "prepare" && w.State == "RESERVED":
			w, err = provisionWorktree(db, g, w)
		case (operation == "reconcile" || operation == "prepare") && w.State == "PROVISIONING":
			w, err = reconcileWorktreeProvision(db, g, w)
		case operation == "retire" || operation == "reconcile" && (w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY"):
			w, err = retireWorktree(db, g, w, *confirm)
		}
		return err
	})
	if err != nil {
		return err
	}
	if operation == "preserve-candidate" {
		_, err = fmt.Fprintln(output, store.Marshal(candidate))
		return err
	}
	_, err = fmt.Fprintln(output, store.Marshal(w))
	return err
}

func previewWorkspaceCleanup(db *store.Store, git committedArtifactGit, w store.Workspace) (string, error) {
	if blocked, err := db.WorkspaceCleanupObligation(w); err != nil || blocked != "" {
		return blocked, err
	}
	return inspectWorkspaceCleanup(git, w)
}

func safeWorkspaceParent(m activation.Manifest, parent string) bool {
	if runtime.GOOS != "windows" || !nativecontrol.IsDirectLocalDirectory(parent) ||
		!nativecontrol.IsDirectLocalDirectory(m.ProjectRoot) || filepath.Clean(parent) != parent ||
		len(parent) > 180 || strings.Contains(parent[len(filepath.VolumeName(parent)):], ":") {
		return false
	}
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return false
	}
	for _, protected := range []string{m.ProjectRoot, m.StateRoot, m.ArtifactRoot} {
		if protected != "" && (pathContains(protected, parent) || pathContains(parent, protected)) {
			return false
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	for _, profile := range []string{filepath.Join(home, ".codex"), os.Getenv("CODEX_HOME")} {
		if profile != "" && (pathContains(profile, parent) || pathContains(parent, profile)) {
			return false
		}
	}
	return true
}

func pathContains(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func provisionWorktree(db *store.Store, g committedArtifactGit, w store.Workspace) (store.Workspace, error) {
	if _, err := os.Lstat(w.Directory); !errors.Is(err, os.ErrNotExist) {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "reserved path is already occupied or unavailable")
	}
	w, err := db.TransitionWorkspace(w, "PROVISIONING", "", "")
	if err != nil {
		return w, err
	}
	// The lock reason ties the observed registration to the durable intent.
	// A lost response is reconciled by readback without a second Git add.
	if _, err := g.workspaceGit(4096, "worktree", "add", "--detach", "--lock", "--reason", workspaceLock(w),
		"--no-relative-paths", "--", w.Directory, w.BaseRevision); err != nil {
		return w, fmt.Errorf("workspace %s provisioning outcome requires reconciliation: %w", w.ID, err)
	}
	return reconcileWorktreeProvision(db, g, w)
}

func workspaceLock(w store.Workspace) string { return "AgentHarness workspace " + w.ID }

func reconcileWorktreeProvision(db *store.Store, g committedArtifactGit, w store.Workspace) (store.Workspace, error) {
	reg, found, err := g.workspaceRegistration(w.Directory)
	if err != nil {
		return w, err
	}
	admin, verifyErr := verifiedWorkspaceAdmin(g, w)
	if !found || !reg.Detached || reg.Head != w.BaseRevision || reg.Lock != workspaceLock(w) || verifyErr != nil {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "provisioning footprint is incomplete or cannot be identified")
	}
	if w.State == "RESERVED" {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "registration appeared before the recorded provisioning attempt")
	}
	marker := filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner")
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, writeErr := file.WriteString(workspaceLock(w) + "\n")
		err = errors.Join(writeErr, file.Sync(), file.Close())
	} else if errors.Is(err, os.ErrExist) {
		owner, readErr := directGitPointer(marker)
		if readErr == nil && owner == workspaceLock(w) {
			err = nil
		}
	}
	if err != nil {
		return db.TransitionWorkspace(w, "QUARANTINED", "", "workspace ownership marker could not be confirmed")
	}
	return db.TransitionWorkspace(w, "READY", admin, "")
}

func inspectWorkspaceCleanup(g committedArtifactGit, w store.Workspace) (string, error) {
	if w.State == "REMOVED" || w.State == "QUARANTINED" {
		return w.State, nil
	}
	if w.State != "READY" && w.State != "CLEANUP_PENDING" && w.State != "CLEANUP_RETRY" {
		return "RECONCILE_PROVISIONING", nil
	}
	reg, found, err := g.workspaceRegistration(w.Directory)
	if err != nil {
		return "", err
	}
	_, directoryErr := os.Lstat(w.Directory)
	_, adminErr := os.Lstat(filepath.Join(g.root, ".git", "worktrees", w.AdminID))
	if (w.State == "CLEANUP_PENDING" || w.State == "CLEANUP_RETRY") && !found && errors.Is(directoryErr, os.ErrNotExist) && errors.Is(adminErr, os.ErrNotExist) {
		return "ABSENT_CONFIRMED", nil
	}
	if directoryErr != nil || !found || !reg.Detached || reg.Head != w.BaseRevision ||
		(reg.Lock != workspaceLock(w) && (w.State == "READY" || reg.Lock != "")) {
		return "REGISTRATION_MISSING_OR_CHANGED", nil
	}
	admin, err := verifiedWorkspaceAdmin(g, w)
	if err != nil {
		return "ADMINISTRATIVE_IDENTITY_CHANGED", nil
	}
	owner, err := directGitPointer(filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner"))
	if err != nil || owner != workspaceLock(w) {
		return "OWNERSHIP_MARKER_MISSING_OR_CHANGED", nil
	}
	if err := verifyPristineWorkspaceAdmin(filepath.Join(g.root, ".git", "worktrees", admin), w.BaseRevision); err != nil {
		return "UNPRESERVED_ADMINISTRATIVE_STATE", nil
	}
	// Inspect the index without asking Git to enter a nested worktree. The
	// raw inventory below classifies tracked, untracked and ignored bytes.
	staged, err := g.scopedGit(w.Directory, "", admin, nil, 1<<20, "diff-index", "--cached", "--raw", "-z",
		"--no-ext-diff", "--no-textconv", "--ignore-submodules=none", w.BaseRevision, "--")
	if err != nil {
		return "", err
	}
	if len(staged) != 0 {
		return "UNPRESERVED_FILES", nil
	}
	return compareWorkspaceFiles(g, w)
}

func retireWorktree(db *store.Store, g committedArtifactGit, w store.Workspace, destructiveAuthorized bool) (store.Workspace, error) {
	if w.State == "REMOVED" || w.State == "QUARANTINED" {
		return w, nil
	}
	if bound, err := db.WorkspaceWriterObligation(w); err != nil {
		return w, err
	} else if bound {
		return w, errors.New("settle the native workspace writer before retirement")
	}
	if _, captured, err := db.WorkspaceArtifactCapture(w); err != nil {
		return w, err
	} else if captured {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "captured workspace requires used-work retirement")
	}
	disposition, err := inspectWorkspaceCleanup(g, w)
	if err != nil {
		return w, err
	}
	switch disposition {
	case "ABSENT_CONFIRMED":
		return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "filesystem and Git registration absent")
	case "RECONCILE_PROVISIONING":
		return w, errors.New("reconcile provisioning before retirement")
	case "ELIGIBLE":
	default:
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	if !destructiveAuthorized {
		return w, nil
	}
	if w.RetryAt != "" {
		next, err := time.Parse(time.RFC3339Nano, w.RetryAt)
		if err != nil || time.Now().Before(next) {
			return w, nil
		}
	}
	if w.Attempts >= 3 {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "workspace cleanup retry budget exhausted")
	}
	w, err = db.TransitionWorkspace(w, "CLEANUP_PENDING", w.AdminID, "")
	if err != nil {
		return w, err
	}
	reg, found, err := g.workspaceRegistration(w.Directory)
	if err != nil || !found {
		return w, errors.New("could not confirm registration before exact removal")
	}
	if reg.Lock == workspaceLock(w) {
		if _, err := g.workspaceGit(4096, "worktree", "unlock", "--", w.Directory); err != nil {
			return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "Git unlock could not be confirmed")
		}
	} else if reg.Lock != "" {
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, "foreign worktree lock")
	}
	disposition, err = inspectWorkspaceCleanup(g, w)
	if err != nil || disposition != "ELIGIBLE" {
		if err != nil {
			return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "workspace could not be inspected before removal")
		}
		return db.TransitionWorkspace(w, "QUARANTINED", w.AdminID, disposition)
	}
	if _, err := g.workspaceGit(4096, "worktree", "remove", "--", w.Directory); err != nil {
		return db.TransitionWorkspace(w, "CLEANUP_RETRY", w.AdminID, "Git removal could not be confirmed")
	}
	disposition, err = inspectWorkspaceCleanup(g, w)
	if err != nil || disposition != "ABSENT_CONFIRMED" {
		return w, errors.New("workspace removal has not converged")
	}
	return db.TransitionWorkspace(w, "REMOVED", w.AdminID, "filesystem and Git registration absent")
}
