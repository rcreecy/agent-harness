package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
	"golang.org/x/sys/windows"
)

type workspaceStorage struct {
	WorkspaceID  string  `json:"workspace_id"`
	State        string  `json:"state"`
	Strategy     string  `json:"strategy"`
	Status       string  `json:"storage_status"`
	LogicalBytes *int64  `json:"observed_regular_file_bytes,omitempty"`
	FreeBytes    *uint64 `json:"volume_free_bytes_available,omitempty"`
}

type workspaceStorageInventory struct {
	Workspaces        []workspaceStorage `json:"workspaces"`
	Truncated         bool               `json:"truncated"`
	ScanStartedAt     string             `json:"scan_started_at"`
	OldestOutstanding string             `json:"oldest_outstanding_workspace_id,omitempty"`
}

func observeCoordinatorWorkspaceStorage(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant) (any, error) {
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return nil, err
	}
	items, more, err := db.CoordinatorWorkspaces(grant)
	if err != nil {
		return nil, err
	}
	oldest, err := db.CoordinatorOldestWorkspace(grant)
	if err != nil {
		return nil, err
	}
	const workspaceLimit = 8
	result := workspaceStorageInventory{Workspaces: make([]workspaceStorage, 0, min(workspaceLimit, len(items))),
		Truncated: more || len(items) > workspaceLimit, ScanStartedAt: time.Now().UTC().Format(time.RFC3339Nano), OldestOutstanding: oldest}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, w := range items[:min(workspaceLimit, len(items))] {
		row := workspaceStorage{WorkspaceID: w.ID, State: w.State, Strategy: w.Strategy, Status: "UNCONFIRMED"}
		if ctx.Err() != nil {
			result.Workspaces = append(result.Workspaces, row)
			continue
		}
		m := binding.Manifest
		if w.ID != filepath.Base(w.Directory) || !sameArtifactPath(m.ProjectRoot, w.Repository) ||
			!safeWorkspaceParent(m, filepath.Dir(w.Directory)) || !nativecontrol.IsDirectLocalDirectory(w.Directory) {
			result.Workspaces = append(result.Workspaces, row)
			continue
		}
		if w.Strategy == "GIT_WORKTREE" {
			git := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: m.ProjectRoot}
			admin, err := verifiedWorkspaceAdmin(git, w)
			if err != nil || admin != w.AdminID || w.AdminID != w.ID {
				result.Workspaces = append(result.Workspaces, row)
				continue
			}
			owner, err := directGitPointer(filepath.Join(m.ProjectRoot, ".git", "worktrees", admin, "agent-harness-owner"))
			if err != nil || owner != workspaceLock(w) {
				result.Workspaces = append(result.Workspaces, row)
				continue
			}
		}
		if grant.WritableCodexProfile != "" && (pathContains(grant.WritableCodexProfile, w.Directory) || pathContains(w.Directory, grant.WritableCodexProfile)) {
			result.Workspaces = append(result.Workspaces, row)
			continue
		}
		size, err := countManagedWorkspaceFileBytes(ctx, w)
		if err != nil {
			result.Workspaces = append(result.Workspaces, row)
			continue
		}
		row.LogicalBytes = &size
		row.Status = "OBSERVED_LOGICAL_BYTES"
		volumeRoot := filepath.VolumeName(w.Directory) + `\`
		volume, err := windows.UTF16PtrFromString(volumeRoot)
		if err == nil && nativecontrol.IsDirectLocalDirectory(volumeRoot) {
			var free uint64
			if err := windows.GetDiskFreeSpaceEx(volume, &free, nil, nil); err == nil {
				row.FreeBytes = &free
			}
		}
		result.Workspaces = append(result.Workspaces, row)
	}
	current, truncated, err := db.CoordinatorWorkspaces(grant)
	if err != nil || truncated != more || len(current) != len(items) {
		return nil, errors.New("workspace inventory changed during storage observation")
	}
	for i := range items {
		if current[i] != items[i] {
			return nil, errors.New("workspace inventory changed during storage observation")
		}
	}
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return nil, err
	}
	if currentOldest, err := db.CoordinatorOldestWorkspace(grant); err != nil || currentOldest != oldest {
		return nil, errors.New("oldest outstanding workspace changed during storage observation")
	}
	return result, nil
}

func countManagedWorkspaceFileBytes(ctx context.Context, w store.Workspace) (int64, error) {
	if w.Strategy == "GIT_WORKTREE" {
		return countWorkspaceFileBytes(ctx, w.Directory)
	}
	switch w.Strategy {
	case "READ_ONLY_SNAPSHOT", "SCRATCH_DIRECTORY", "ARTIFACT_DIRECTORY":
		var size int64
		err := nativecontrol.WithDirectoryIdentity(w.Directory, w.AdminID, func() error {
			var err error
			size, err = countWorkspaceFileBytes(ctx, w.Directory)
			return err
		})
		return size, err
	default:
		return 0, errors.New("workspace strategy has no supported storage observation")
	}
}

func countWorkspaceFileBytes(ctx context.Context, root string) (int64, error) {
	before, err := os.Lstat(root)
	if err != nil || !before.IsDir() || !nativecontrol.IsDirectLocalDirectory(root) {
		return 0, errors.New("workspace storage directory is unavailable or indirect")
	}
	var total int64
	entries := 0
	opened, err := os.OpenRoot(root)
	if err != nil {
		return 0, err
	}
	defer opened.Close()
	actual, err := opened.Stat(".")
	if err != nil || !os.SameFile(before, actual) || !pathIsDirect(root) {
		return 0, errors.New("workspace storage directory changed during opening")
	}
	var scan func(string, fs.FileInfo, int) error
	scan = func(rel string, expected fs.FileInfo, depth int) error {
		if depth > 64 {
			return errors.New("workspace storage observation exceeded its depth bound")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, err := opened.Open(rel)
		if err != nil {
			return err
		}
		defer dir.Close()
		if info, err := dir.Stat(); err != nil || !os.SameFile(expected, info) {
			return errors.New("workspace directory changed during storage observation")
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			children, err := dir.ReadDir(64)
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			for _, child := range children {
				entries++
				if entries > 10000 {
					return errors.New("workspace storage observation exceeded its entry bound")
				}
				path := filepath.Join(rel, child.Name())
				info, err := opened.Lstat(path)
				if err != nil {
					return err
				}
				attrs, ok := info.Sys().(*syscall.Win32FileAttributeData)
				if info.Mode()&fs.ModeSymlink != 0 || !ok || attrs.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
					return errors.New("workspace storage observation encountered an indirect path")
				}
				if info.IsDir() {
					if err := scan(path, info, depth+1); err != nil {
						return err
					}
					continue
				}
				if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > 1<<50-total {
					return errors.New("workspace storage observation encountered unsupported file metadata")
				}
				total += info.Size()
			}
		}
	}
	err = scan(".", actual, 0)
	if current, statErr := os.Lstat(root); err == nil && (statErr != nil || !os.SameFile(before, current) || !pathIsDirect(root)) {
		return 0, errors.New("workspace storage directory changed during observation")
	}
	return total, err
}
