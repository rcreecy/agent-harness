package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

func runArtifactCandidate(args []string, output io.Writer) error {
	f := flag.NewFlagSet("task prepare-artifact", flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	task := f.String("task", "", "handed-off task ID")
	version := f.Int("expected-version", 0, "current handoff version")
	base := f.String("base", "", "exact current Git HEAD or the managed worktree's pinned base")
	workspace := f.String("workspace", "", "managed worktree ID for custody-attested capture")
	git := f.String("git", "", "approved local Git executable")
	confirm := f.Bool("confirm", false, "confirm the writer is stopped, attest source custody, and authorize local candidate creation")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !*confirm || *root == "" || *task == "" || *version < 1 || !artifactGitOID.MatchString(*base) {
		return errors.New("artifact preparation requires project root, task, handoff version, exact base and confirmation")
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
	if *workspace != "" {
		if !workspaceIDPattern.MatchString(*workspace) {
			return errors.New("artifact capture requires an exact workspace UUID")
		}
		return db.WithWorkspaceArtifactLock(*task, func() error {
			return db.WithWorkspaceLock(*workspace, func() error {
				capture, err := prepareWorkspaceArtifact(db, binding.Manifest, *git, *workspace, *task, *version, *base)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(output, store.Marshal(capture))
				return err
			})
		})
	}
	var result map[string]any
	err = db.WithDispatchLock(func() error {
		target, err := db.CommittedArtifactTarget(binding.Manifest.ProjectID, *task)
		if err != nil {
			return err
		}
		if target.Version != *version {
			return errors.New("artifact handoff version changed")
		}
		g := committedArtifactGit{executable: *git, root: binding.Manifest.ProjectRoot}
		candidate, err := g.prepareCandidate(target, *base, binding.Manifest.StateRoot)
		if err != nil {
			return err
		}
		if current, err := db.CommittedArtifactTarget(binding.Manifest.ProjectID, *task); err != nil || current != target {
			return errors.New("artifact handoff changed while its candidate was prepared")
		}
		result = map[string]any{"ok": true, "task_id": *task, "expected_version": *version,
			"base": *base, "candidate": candidate.Revision, "path": candidate.Path, "sha256": candidate.SHA256, "state": "CANDIDATE_PREPARED"}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, store.Marshal(result))
	return err
}

func (g committedArtifactGit) prepareCandidate(target store.CommittedArtifactVerificationTarget, base, stateRoot string) (store.CommittedArtifactObservation, error) {
	if err := g.confirmHead(base); err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	observed, err := g.buildArtifactCandidate(target, g.root, base, stateRoot)
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	if err := g.confirmHead(base); err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	return observed, nil
}

func (g committedArtifactGit) buildArtifactCandidate(target store.CommittedArtifactVerificationTarget, source, base, stateRoot string) (store.CommittedArtifactObservation, error) {
	content, err := readArtifactCandidate(source, target.Path)
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(content)) != target.ExpectedSHA256 {
		return store.CommittedArtifactObservation{}, errors.New("working artifact does not match the immutable SHA-256")
	}
	mode, err := g.artifactFileMode(base, target.Path)
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	if mode == "" {
		mode = "100644"
	}
	candidate, err := g.buildGitCandidate(base, stateRoot, []artifactCandidateFile{{Path: target.Path, Mode: mode, Content: content}})
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	return g.verifyArtifactCandidate(target, base, candidate)
}

type artifactCandidateFile struct {
	Path, Mode string
	Content    []byte
}

func (g committedArtifactGit) buildGitCandidate(base, stateRoot string, files []artifactCandidateFile) (string, error) {
	dir, err := os.MkdirTemp(stateRoot, "artifact-index-")
	if err != nil {
		return "", err
	}
	defer os.Remove(dir)
	index := filepath.Join(dir, "index")
	defer os.Remove(index)
	defer os.Remove(index + ".lock")
	if _, err := g.plumbing(index, nil, 0, "read-tree", base); err != nil {
		return "", err
	}
	object := func(input io.Reader, args ...string) (string, error) {
		data, err := g.plumbing(index, input, 66, args...)
		oid := strings.TrimSpace(string(data))
		if err != nil {
			return "", err
		}
		if !artifactGitOID.MatchString(oid) || len(oid) != len(base) {
			return "", errors.New("Git returned an invalid candidate object ID")
		}
		return oid, nil
	}
	var entries strings.Builder
	for _, file := range files {
		blob, err := object(bytes.NewReader(file.Content), "hash-object", "-w", "--no-filters", "--stdin")
		if err != nil {
			return "", err
		}
		entries.WriteString(file.Mode + " " + blob + "\t" + file.Path + "\x00")
	}
	if _, err := g.plumbing(index, strings.NewReader(entries.String()), 0, "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := object(nil, "write-tree")
	if err != nil {
		return "", err
	}
	return object(nil, "commit-tree", tree, "-p", base, "-m", "Prepare Agent Harness artifact candidate")
}

func (g committedArtifactGit) artifactFileMode(revision, path string) (string, error) {
	entry, err := g.read(1024, "ls-tree", "-z", "--full-tree", revision, "--", path)
	if err != nil || len(entry) == 0 {
		return "", err
	}
	metadata, foundPath, ok := bytes.Cut(entry, []byte{'\t'})
	fields := strings.Fields(string(metadata))
	if !ok || string(foundPath) != path+"\x00" || len(fields) != 3 ||
		(fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
		return "", errors.New("candidate can only create or update a regular Git file")
	}
	return fields[0], nil
}

func (g committedArtifactGit) verifyArtifactCandidate(target store.CommittedArtifactVerificationTarget, base, candidate string) (store.CommittedArtifactObservation, error) {
	if !artifactGitOID.MatchString(base) || !artifactGitOID.MatchString(candidate) || len(base) != len(candidate) {
		return store.CommittedArtifactObservation{}, errors.New("artifact candidate requires exact Git object IDs")
	}
	if err := validateArtifactCandidatePath(target.Path); err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	commit, err := g.read(16384, "cat-file", "commit", candidate)
	header, _, ok := bytes.Cut(commit, []byte("\n\n"))
	parents := 0
	for _, line := range strings.Split(string(header), "\n") {
		if strings.HasPrefix(line, "parent ") {
			if line != "parent "+base {
				return store.CommittedArtifactObservation{}, errors.New("artifact candidate parent differs from the pinned workspace base")
			}
			parents++
		}
	}
	if err != nil || !ok || parents != 1 {
		return store.CommittedArtifactObservation{}, errors.New("artifact candidate parent differs from the pinned workspace base")
	}
	changed, err := g.read(1024, "diff-tree", "--no-commit-id", "--no-renames", "--no-ext-diff", "--no-textconv", "--name-only", "-r", "-z", base, candidate)
	if err != nil || string(changed) != target.Path+"\x00" {
		return store.CommittedArtifactObservation{}, errors.New("candidate needs exactly one changed path matching its artifact policy")
	}
	mode, err := g.artifactFileMode(base, target.Path)
	if err != nil {
		return store.CommittedArtifactObservation{}, err
	}
	if mode == "" {
		mode = "100644"
	}
	if candidateMode, err := g.artifactFileMode(candidate, target.Path); err != nil || candidateMode != mode {
		return store.CommittedArtifactObservation{}, errors.New("candidate file mode differs from the authorized artifact mode")
	}
	observed, err := g.observe(candidate, target.Path)
	if err != nil || observed.SHA256 != target.ExpectedSHA256 {
		return store.CommittedArtifactObservation{}, errors.New("candidate blob verification failed")
	}
	return observed, nil
}

func validateArtifactCandidatePath(path string) error {
	if !filepath.IsLocal(filepath.FromSlash(path)) || strings.ContainsAny(path, "\\:\x00") {
		return errors.New("artifact path must remain inside the checkout")
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || strings.EqualFold(strings.TrimRight(part, " ."), ".git") || strings.TrimRight(part, " .") != part {
			return errors.New("artifact path cannot address Git metadata or ambiguous local paths")
		}
	}
	return nil
}

func readArtifactCandidate(root, path string) ([]byte, error) {
	if err := validateArtifactCandidatePath(path); err != nil {
		return nil, err
	}
	relative := filepath.FromSlash(path)
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer checkout.Close()
	location := filepath.Join(root, relative)
	before, err := checkout.Lstat(relative)
	resolved, resolveErr := filepath.EvalSymlinks(location)
	if err != nil || resolveErr != nil || !sameArtifactPath(resolved, location) ||
		!before.Mode().IsRegular() || before.Size() > store.MaxArtifactBytes {
		return nil, errors.New("artifact candidate requires a direct bounded regular file")
	}
	file, err := checkout.Open(relative)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() {
		return nil, errors.New("artifact changed while it was opened")
	}
	content, err := io.ReadAll(io.LimitReader(file, store.MaxArtifactBytes+1))
	if err != nil || int64(len(content)) != opened.Size() || len(content) > store.MaxArtifactBytes {
		return nil, errors.New("could not read an exact bounded working artifact")
	}
	return content, nil
}
