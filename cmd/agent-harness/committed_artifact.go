package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

var artifactGitOID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func runCommittedArtifactAdmission(args []string) error {
	f := flag.NewFlagSet("task admit-artifact", flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	mission := f.String("mission", "", "existing mission ID")
	objective := f.String("objective", "", "bounded task objective")
	role := f.String("role", "implementation", "required worker role")
	path := f.String("path", "", "regular file path in the Git commit")
	digest := f.String("sha256", "", "expected lowercase SHA-256 of the raw committed bytes")
	confirm := f.Bool("confirm", false, "authorize the immutable verification policy")
	var dependencies []string
	f.Func("depends-on", "prerequisite task ID in this mission, repeatable", func(taskID string) error {
		dependencies = append(dependencies, taskID)
		return nil
	})
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !*confirm || *root == "" || *objective == "" || *path == "" || *digest == "" {
		return errors.New("artifact admission requires project root, objective, Git path, expected SHA-256 and confirmation")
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
	projectID := binding.Manifest.ProjectID
	created, task, err := db.AdmitCommittedArtifactTask(projectID, *mission, *objective, *role, *path, *digest, dependencies)
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "task_id": task.ID, "mission_id": created.MissionID,
		"project_id": projectID, "required_gate": task.RequiredGate, "state": task.State, "path": *path, "sha256": *digest}))
	return nil
}

func runCommittedArtifactVerification(args []string) error {
	f := flag.NewFlagSet("task verify-artifact", flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	task := f.String("task", "", "handed-off task ID")
	version := f.Int("expected-version", 0, "current task version")
	revision := f.String("revision", "", "full lowercase Git commit ID")
	git := f.String("git", "", "absolute operator-approved Git executable")
	confirm := f.Bool("confirm", false, "authorize verification and acceptance of the exact revision")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !*confirm || *root == "" || *task == "" || *version < 1 || !artifactGitOID.MatchString(*revision) {
		return errors.New("artifact verification requires project root, task, current version, exact revision and confirmation")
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
	target, err := db.CommittedArtifactTarget(binding.Manifest.ProjectID, *task)
	if err != nil {
		return err
	}
	reader := committedArtifactGit{executable: *git, root: binding.Manifest.ProjectRoot}
	result, err := reader.verify(target, *version, *revision, func(observation store.CommittedArtifactObservation, confirmHead func() error) (string, error) {
		return db.AcceptCommittedArtifact(target, observation, confirmHead)
	})
	if err != nil {
		return err
	}
	fmt.Println(store.Marshal(result))
	return nil
}

func (g committedArtifactGit) verify(target store.CommittedArtifactVerificationTarget, version int, revision string,
	accept func(store.CommittedArtifactObservation, func() error) (string, error)) (map[string]any, error) {
	if target.Version != version {
		return nil, errors.New("artifact task version changed")
	}
	head, err := g.currentHead()
	if err != nil {
		return nil, err
	}
	if revision == "" {
		revision = head
	}
	if revision != head {
		return nil, errors.New("artifact verification revision differs from the installed project's Git HEAD")
	}
	confirmHead := func() error { return g.confirmHead(revision) }
	observation, err := g.observe(revision, target.Path)
	if err != nil {
		return nil, err
	}
	id, err := accept(observation, confirmHead)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "task_id": target.TaskID, "state": "ACCEPTED",
		"evidence_id": id, "revision": observation.Revision, "path": observation.Path,
		"sha256": observation.SHA256, "size": observation.Size, "assurance": "OBSERVED"}, nil
}

type committedArtifactGit struct {
	executable string
	root       string
}

func (g committedArtifactGit) confirmHead(revision string) error {
	if !artifactGitOID.MatchString(revision) {
		return errors.New("artifact verification requires a full lowercase Git commit ID")
	}
	head, err := g.currentHead()
	if err != nil {
		return err
	}
	if head != revision {
		return errors.New("artifact verification revision differs from the installed project's Git HEAD")
	}
	return nil
}

func (g committedArtifactGit) currentHead() (string, error) {
	out, err := g.read(132, "rev-parse", "HEAD", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	refs := strings.Fields(string(out))
	if len(refs) != 2 || refs[0] != refs[1] || !artifactGitOID.MatchString(refs[0]) {
		return "", errors.New("artifact verification requires an exact Git HEAD commit")
	}
	return refs[0], nil
}

func (g committedArtifactGit) observe(revision, path string) (store.CommittedArtifactObservation, error) {
	contents, err := g.readArtifactBlob(revision, path, store.MaxArtifactBytes)
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	digest := sha256.Sum256(contents)
	return store.CommittedArtifactObservation{Revision: revision, Path: path, SHA256: hex.EncodeToString(digest[:]), Size: int64(len(contents))}, nil
}

func (g committedArtifactGit) readArtifactBlob(revision, path string, maxBytes int64) ([]byte, error) {
	return g.readArtifactBlobWithMode(revision, path, maxBytes, "")
}

func (g committedArtifactGit) readArtifactBlobWithMode(revision, path string, maxBytes int64, mode string) ([]byte, error) {
	if !artifactGitOID.MatchString(revision) {
		return nil, errors.New("artifact verification requires a full lowercase Git commit ID")
	}
	entry, err := g.read(1024, "ls-tree", "-z", "-l", "--full-tree", revision, "--", path)
	if err != nil {
		return nil, err
	}
	metadata, foundPath, ok := bytes.Cut(entry, []byte{'\t'})
	fields := strings.Fields(string(metadata))
	if !ok || string(foundPath) != path+"\x00" || len(fields) != 4 ||
		(fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" ||
		len(fields[2]) != len(revision) || !artifactGitOID.MatchString(fields[2]) {
		return nil, errors.New("the required path is not an exact regular Git blob in the specified commit")
	}
	if mode != "" && fields[0] != mode {
		return nil, errors.New("Git blob is outside its authorized file mode")
	}

	size, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || size < 0 || size > maxBytes {
		return nil, errors.New("committed artifact exceeds the verification size limit")
	}
	contents, err := g.read(size, "cat-file", "blob", fields[2])
	if err != nil {
		return nil, err
	}
	if int64(len(contents)) != size {
		return nil, errors.New("committed artifact length differs from its Git tree entry")
	}
	return contents, nil
}

func (g committedArtifactGit) read(limit int64, args ...string) ([]byte, error) {
	return g.plumbing("", nil, limit, args...)
}

func (g committedArtifactGit) plumbing(index string, input io.Reader, limit int64, args ...string) ([]byte, error) {
	return g.scopedGit(g.root, index, "", input, limit, args...)
}

func (g committedArtifactGit) scopedGit(worktree, index, workspaceAdmin string, input io.Reader, limit int64, args ...string) ([]byte, error) {
	return g.scopedGitRead(worktree, index, workspaceAdmin, input, limit, nil, args...)
}

func (g committedArtifactGit) scopedGitRead(worktree, index, workspaceAdmin string, input io.Reader, limit int64,
	read func(io.Reader) ([]byte, error), args ...string,
) ([]byte, error) {
	fixed, err := g.scopedGitArgs(worktree, index, workspaceAdmin)
	if err != nil {
		return nil, err
	}
	return g.executeGit(g.root, index, input, limit, read, append(fixed, args...)...)
}

func (g committedArtifactGit) scopedGitArgs(worktree, index, workspaceAdmin string) ([]string, error) {
	if err := nativecontrol.ValidateExecutable(g.executable); err != nil {
		return nil, errors.New("artifact verification requires an approved direct local Git executable")
	}
	gitDir, err := directArtifactGitDirectory(g.root)
	if err != nil {
		return nil, err
	}
	settings, err := g.execute(os.TempDir(), 64<<10, "config", "--file", filepath.Join(gitDir, "config"), "--no-includes", "--null", "--name-only", "--list")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(string(settings), "\x00") {
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "include.") || strings.HasPrefix(name, "includeif.") ||
			name == "core.worktree" || name == "extensions.worktreeconfig" {
			return nil, errors.New("artifact verification requires Git metadata without external configuration or alternate worktrees")
		}
		if workspaceAdmin != "" && (strings.HasPrefix(name, "filter.") || name == "core.attributesfile") {
			return nil, errors.New("managed worktrees require a repository without external content filters or attributes")
		}
	}
	if workspaceAdmin != "" && !sameArtifactPath(worktree, g.root) {
		gitDir = filepath.Join(gitDir, "worktrees", workspaceAdmin)
	}
	fixed := []string{"--git-dir=" + gitDir, "--work-tree=" + worktree, "--no-pager", "--no-optional-locks", "--no-replace-objects",
		"--no-lazy-fetch", "--literal-pathspecs", "-c", "protocol.allow=never"}
	if workspaceAdmin != "" {
		fixed = append(fixed, "-c", "core.hooksPath="+os.DevNull, "-c", "core.fsmonitor=false",
			"-c", "core.untrackedCache=false", "-c", "core.splitIndex=false", "-c", "core.sparseCheckout=false",
			"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "core.protectNTFS=true", "-c", "core.protectHFS=true")
	}
	if index != "" {
		fixed = append(fixed, "-c", "core.hooksPath="+filepath.Dir(index), "-c", "core.fsmonitor=false",
			"-c", "core.splitIndex=false", "-c", "core.sparseCheckout=false", "-c", "gc.auto=0",
			"-c", "commit.gpgSign=false", "-c", "user.name=Agent Harness", "-c", "user.email=agent-harness@localhost")
	}
	return fixed, nil
}

func (g committedArtifactGit) execute(directory string, limit int64, args ...string) ([]byte, error) {
	return g.executeWithInput(directory, "", nil, limit, args...)
}

func (g committedArtifactGit) executeWithInput(directory, index string, input io.Reader, limit int64, args ...string) ([]byte, error) {
	return g.executeGit(directory, index, input, limit, nil, args...)
}

func (g committedArtifactGit) executeGit(directory, index string, input io.Reader, limit int64,
	read func(io.Reader) ([]byte, error), args ...string,
) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := g.artifactGitProcess(ctx, directory, index, args...)
	cmd.Stdin = input
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if read == nil {
		read = io.ReadAll
	}
	data, readErr := read(io.LimitReader(stdout, limit+1))
	_ = stdout.Close()
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, fmt.Errorf("bounded Git artifact observation failed: %w", readErr)
	}
	if int64(len(data)) > limit {
		return nil, errors.New("bounded Git artifact observation failed")
	}
	if waitErr != nil {
		return nil, fmt.Errorf("bounded Git artifact observation failed: %w", waitErr)
	}
	return data, nil
}

func (g committedArtifactGit) artifactGitProcess(ctx context.Context, directory, index string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, g.executable, args...)
	cmd.Dir = directory
	for _, name := range []string{"SystemRoot", "WINDIR", "COMSPEC", "TEMP", "TMP"} {
		if value, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=",
		"GIT_CEILING_DIRECTORIES="+directory, "GIT_ATTR_NOSYSTEM=1")
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	return cmd
}

func directArtifactGitDirectory(root string) (string, error) {
	gitDir := filepath.Join(root, ".git")
	for _, relative := range []string{".", "objects", "config", "HEAD"} {
		path := filepath.Join(gitDir, relative)
		resolved, resolveErr := filepath.EvalSymlinks(path)
		info, statErr := os.Lstat(path)
		if resolveErr != nil || statErr != nil || !sameArtifactPath(resolved, path) {
			return "", errors.New("artifact verification requires direct local Git metadata")
		}
		if relative == "." || relative == "objects" {
			if !info.IsDir() {
				return "", errors.New("artifact verification requires direct Git metadata and object directories")
			}
		} else if !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 64<<10 {
			return "", errors.New("artifact verification requires bounded regular Git metadata files")
		}
	}
	if err := verifyArtifactGitMetadata(gitDir); err != nil {
		return "", err
	}
	for _, path := range []string{filepath.Join(gitDir, "commondir"), filepath.Join(gitDir, "config.worktree"),
		filepath.Join(gitDir, "objects", "info", "alternates"), filepath.Join(gitDir, "objects", "info", "http-alternates")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return "", errors.New("artifact verification requires an ordinary repository with its own object store")
		}
	}
	return gitDir, nil
}

func verifyArtifactGitMetadata(gitDir string) error {
	const maxMetadataEntries = 20_000
	remaining := maxMetadataEntries
	for _, relative := range []string{"refs", "objects", "packed-refs", "reftable"} {
		path := filepath.Join(gitDir, relative)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && relative != "objects" {
			continue
		}
		if err != nil || (relative == "packed-refs" && !info.Mode().IsRegular()) ||
			(relative != "packed-refs" && !info.IsDir()) || inspectArtifactGitEntry(path, info, &remaining) != nil {
			return errors.New("artifact verification could not confirm a bounded direct local Git metadata store")
		}
	}
	return nil
}

func inspectArtifactGitEntry(path string, info os.FileInfo, remaining *int) error {
	*remaining -= 1
	if *remaining < 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		return errors.New("Git metadata contains a nonregular entry or exceeds the inspection limit")
	}
	if !info.IsDir() {
		return nil
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !sameArtifactPath(resolved, path) {
		return errors.New("Git metadata directory is not direct")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	entries, err := file.Readdir(*remaining + 1)
	_ = file.Close()
	if (err != nil && !errors.Is(err, io.EOF)) || len(entries) > *remaining {
		return errors.New("Git metadata directory exceeds the inspection limit or could not be read")
	}
	for _, entry := range entries {
		if err := inspectArtifactGitEntry(filepath.Join(path, entry.Name()), entry, remaining); err != nil {
			return err
		}
	}
	return nil
}

func sameArtifactPath(resolved, expected string) bool {
	return resolved == expected || runtime.GOOS == "windows" && strings.EqualFold(resolved, expected)
}
