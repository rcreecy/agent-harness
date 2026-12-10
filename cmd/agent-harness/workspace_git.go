package main

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func checkWorktreeProvisioningSource(m activation.Manifest, git string, w store.Workspace) error {
	if !safeWorkspaceParent(m, filepath.Dir(w.Directory)) || w.ID != filepath.Base(w.Directory) {
		return errors.New("writer worktree is outside the managed directory boundary")
	}
	for _, name := range []string{".codex", ".mcp.json"} {
		if _, err := os.Lstat(filepath.Join(w.Directory, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("managed writer workspace contains unverified local Codex configuration")
		}
	}
	g := committedArtifactGit{executable: git, root: m.ProjectRoot}
	state, err := inspectWorkspaceCleanup(g, w)
	if err != nil || state != "ELIGIBLE" {
		return errors.New("writer provisioning requires a verified pristine managed worktree")
	}
	return nil
}

type workspaceRegistration struct {
	Head, Lock string
	Detached   bool
}

const (
	maxWorkspaceEntries = 50000
	maxWorkspaceBytes   = 512 << 20
)

func (g committedArtifactGit) workspaceGit(limit int64, args ...string) ([]byte, error) {
	return g.scopedGit(g.root, "", "-", nil, limit, args...)
}

// The workspace pool and repository config must remain in custody across the
// checkout. Refuse an existing indirect Git administrative pool before Git
// can create or update a worktree registration under it.
func withWorktreePreparationCustody(g committedArtifactGit, pool string, fn func() error) error {
	admin := filepath.Join(g.root, ".git", "worktrees")
	return withIntegrationGitConfig(g, func() error {
		if _, err := directArtifactGitDirectory(g.root); err != nil {
			return err
		}
		if err := os.Mkdir(admin, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return withReadOnlyFileCustody([]string{pool, admin}, func() error {
			if !nativecontrol.IsDirectLocalDirectory(admin) || !nativecontrol.IsDirectLocalDirectory(pool) {
				return errors.New("worktree administrative root and pool must be direct local directories")
			}
			return fn()
		})
	})
}

func (g committedArtifactGit) workspaceRegistration(directory string) (workspaceRegistration, bool, error) {
	b, err := g.workspaceGit(1<<20, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return workspaceRegistration{}, false, err
	}
	var result workspaceRegistration
	var found bool
	for _, record := range strings.Split(string(b), "\x00\x00") {
		fields := strings.Split(record, "\x00")
		path, ok := strings.CutPrefix(fields[0], "worktree ")
		if !ok || !sameArtifactPath(filepath.Clean(path), directory) {
			continue
		}
		if found {
			return result, false, errors.New("duplicate workspace registrations")
		}
		found = true
		for _, field := range fields[1:] {
			switch {
			case strings.HasPrefix(field, "HEAD "):
				result.Head = strings.TrimPrefix(field, "HEAD ")
			case field == "detached":
				result.Detached = true
			case field == "locked" || strings.HasPrefix(field, "locked "):
				result.Lock = strings.TrimPrefix(field, "locked ")
			}
		}
	}
	return result, found, nil
}

func verifyWorkspaceBase(g committedArtifactGit, revision string) error {
	if !artifactGitOID.MatchString(revision) {
		return errors.New("workspace base must be a full lowercase Git commit ID")
	}
	commit, err := g.workspaceGit(66, "rev-parse", "--verify", revision+"^{commit}")
	if err != nil || strings.TrimSpace(string(commit)) != revision {
		return errors.New("workspace base is not an exact local commit")
	}
	tree, err := g.workspaceGit(8<<20, "ls-tree", "-r", "-t", "-l", "-z", revision)
	if err != nil {
		return err
	}
	var size int64
	entries := 2 // Checkout root and .git pointer.
	for _, entry := range bytes.Split(tree, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		entries++
		if entries > maxWorkspaceEntries {
			return errors.New("workspace base exceeds the entry limit")
		}
		header, name, ok := bytes.Cut(entry, []byte{'\t'})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 4 || !filepath.IsLocal(filepath.FromSlash(string(name))) {
			return errors.New("workspace base contains an unclassifiable path")
		}
		if fields[0] == "040000" && fields[1] == "tree" {
			continue
		}
		if (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" {
			return errors.New("managed worktree base contains nonregular entries")
		}
		n, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || n < 0 || n > maxWorkspaceBytes-size {
			return errors.New("workspace base exceeds the byte limit")
		}
		size += n
	}
	return nil
}

func pathIsDirect(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && sameArtifactPath(resolved, path)
}

func directGitPointer(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !pathIsDirect(path) || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 4096 {
		return "", errors.New("workspace Git pointer is unavailable or indirect")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return "", errors.New("workspace Git pointer changed while opening")
	}
	b, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(b) > 4096 {
		return "", errors.New("workspace Git pointer could not be read")
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r"), nil
}

func (g committedArtifactGit) verifyWorkspaceCleanupAdmin(root, base, head string) error {
	// Git's initialized metadata includes the index, linked checkout pointers,
	// a HEAD reflog and empty per-worktree refs. Operations such as rebase or
	// cherry-pick add different paths and must preserve them for inspection.
	allowed := map[string]bool{
		".": true, "logs": true, "refs": true,
		"HEAD": false, "ORIG_HEAD": false, "index": false,
		"commondir": false, "gitdir": false, "locked": false, "agent-harness-owner": false,
		filepath.Join("logs", "HEAD"): false,
	}
	if head != base {
		allowed["COMMIT_EDITMSG"] = false
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		isDir, ok := allowed[rel]
		if !ok || d.IsDir() != isDir || !pathIsDirect(path) || (!isDir && d.Type() != 0) {
			return errors.New("unexpected worktree administrative entry")
		}
		if named, err := hasNamedWorkspaceStream(path); err != nil || named {
			return errors.New("worktree administrative stream is present or unconfirmed")
		}
		if rel == "COMMIT_EDITMSG" {
			commit, err := g.read(16384, "cat-file", "commit", head)
			_, message, ok := bytes.Cut(commit, []byte("\n\n"))
			contents, readErr := directGitPointer(path)
			if err != nil || !ok || readErr != nil || contents != strings.TrimSuffix(string(message), "\n") {
				return errors.New("worktree has an unpreserved commit message")
			}
		}
		if rel == "HEAD" || rel == "ORIG_HEAD" {
			expected := head
			if rel == "ORIG_HEAD" {
				expected = base
			}
			content, err := directGitPointer(path)
			if err != nil || content != expected {
				return errors.New("unexpected worktree revision in metadata")
			}
		}
		if rel == filepath.Join("logs", "HEAD") {
			log, err := directGitPointer(path)
			entries := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "\n")
			if err != nil || !strings.HasPrefix(entries[0], strings.Repeat("0", len(base))+" "+base+" ") {
				return errors.New("worktree creation history is unconfirmed")
			}
			if head == base && len(entries) == 1 {
				return nil
			}
			if head == base || len(entries) != 2 || !strings.HasPrefix(entries[1], base+" "+head+" ") {
				return errors.New("worktree has additional revision history")
			}
		}
		return nil
	})
}

func verifiedWorkspaceAdmin(g committedArtifactGit, w store.Workspace) (string, error) {
	dotGit := filepath.Join(w.Directory, ".git")
	forward, err := directGitPointer(dotGit)
	target, ok := strings.CutPrefix(forward, "gitdir: ")
	adminRoot := filepath.Join(g.root, ".git", "worktrees")
	target = filepath.Clean(target)
	admin := filepath.Base(target)
	if err != nil || !ok || admin != w.ID || (w.AdminID != "" && admin != w.AdminID) ||
		!sameArtifactPath(target, filepath.Join(adminRoot, admin)) || !pathIsDirect(w.Directory) || !pathIsDirect(target) {
		return "", errors.New("workspace administrative identity could not be confirmed")
	}
	reverse, err := directGitPointer(filepath.Join(target, "gitdir"))
	if err != nil || !sameArtifactPath(filepath.Clean(reverse), dotGit) {
		return "", errors.New("workspace registration does not point back to its exact directory")
	}
	common, err := directGitPointer(filepath.Join(target, "commondir"))
	if err != nil || common != "../.." {
		return "", errors.New("workspace registration does not point to the expected shared repository")
	}
	return admin, nil
}

// Inspect bytes independently of the worktree index and git-status hints. Git
// can omit changed tracked files marked assume-unchanged or skip-worktree.
func compareWorkspaceFiles(g committedArtifactGit, w store.Workspace, revision string, verifyObjects bool) (string, error) {
	tree, err := g.workspaceGit(8<<20, "ls-tree", "-r", "-z", revision)
	if err != nil {
		return "", err
	}
	type entry struct{ mode, oid string }
	files := map[string]entry{}
	objects := make([]string, 0)
	seenObjects := map[string]bool{}
	dirs := map[string]bool{".": true}
	for _, raw := range bytes.Split(tree, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		header, name, ok := bytes.Cut(raw, []byte{'\t'})
		fields := strings.Fields(string(header))
		path := filepath.FromSlash(string(name))
		if !ok || len(fields) != 3 || fields[1] != "blob" || !artifactGitOID.MatchString(fields[2]) ||
			len(fields[2]) != len(w.BaseRevision) || !filepath.IsLocal(path) {
			return "", errors.New("could not classify the exact workspace tree")
		}
		files[path] = entry{fields[0], fields[2]}
		if verifyObjects && !seenObjects[fields[2]] {
			if len(objects) == maxWorkspaceEntries {
				return "", errors.New("workspace object inventory exceeds the inspection bound")
			}
			seenObjects[fields[2]] = true
			objects = append(objects, fields[2])
		}
		for parent := filepath.Dir(path); !dirs[parent]; parent = filepath.Dir(parent) {
			dirs[parent] = true
		}
	}
	root, err := os.OpenRoot(w.Directory)
	if err != nil {
		return "", err
	}
	defer root.Close()
	var total int64
	count := 0
	err = filepath.WalkDir(w.Directory, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		count++
		if count > maxWorkspaceEntries {
			return errors.New("workspace inventory exceeds the inspection bound")
		}
		if !pathIsDirect(path) || (d.Type() != 0 && !d.IsDir()) {
			return errWorkspaceIndirect
		}
		if named, err := hasNamedWorkspaceStream(path); err != nil {
			return err
		} else if named {
			return errWorkspaceExtra
		}
		rel, err := filepath.Rel(w.Directory, path)
		if err != nil {
			return err
		}
		if rel == ".git" && !d.IsDir() {
			return nil
		}
		if d.IsDir() {
			if !dirs[rel] {
				return errWorkspaceExtra
			}
			return nil
		}
		base, ok := files[rel]
		if !ok {
			return errWorkspaceExtra
		}
		if err := compareWorkspaceBlob(root, rel, base.mode, base.oid, &total); err != nil {
			return err
		}
		delete(files, rel)
		return nil
	})
	switch {
	case errors.Is(err, errWorkspaceIndirect):
		return "INDIRECT_OR_NONREGULAR_ENTRY", nil
	case errors.Is(err, errWorkspaceExtra):
		return "UNPRESERVED_FILES", nil
	case errors.Is(err, errWorkspaceChanged), err == nil && len(files) != 0:
		return "TRACKED_CONTENT_DIFFERS_FROM_BASE", nil
	case err != nil:
		return "", err
	}
	if verifyObjects {
		if err := verifyWorkspaceBlobs(g, objects); err != nil {
			return "", err
		}
	}
	return "ELIGIBLE", nil
}

func verifyWorkspaceBlobs(g committedArtifactGit, objects []string) error {
	if len(objects) == 0 {
		return nil
	}
	// A bounded batch proves local object readability without depending on a
	// remote or an alternate store. The raw checkout scan has bounded the sum
	// of the expected blob sizes. Verify their object IDs from the actual bytes.
	input := strings.NewReader(strings.Join(objects, "\n") + "\n")
	limit := int64(maxWorkspaceBytes) + int64(len(objects))*128
	_, err := g.scopedGitRead(g.root, "", "-", input, limit, func(output io.Reader) ([]byte, error) {
		return nil, readWorkspaceBlobs(bufio.NewReaderSize(output, 4096), objects)
	}, "cat-file", "--batch")
	return err
}

func readWorkspaceBlobs(reader *bufio.Reader, objects []string) error {
	var remaining int64 = maxWorkspaceBytes
	for _, oid := range objects {
		header, err := reader.ReadSlice('\n')
		if err != nil || len(header) > 128 {
			return errors.New("workspace blob response is incomplete")
		}
		fields := strings.Fields(string(header))
		if len(fields) != 3 || fields[0] != oid || fields[1] != "blob" {
			return errors.New("workspace blob is missing or has a different type")
		}
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 || size > remaining {
			return errors.New("workspace blob exceeds the inspection bound")
		}
		digest := workspaceBlobHash(oid, size)
		if _, err := io.CopyN(digest, reader, size); err != nil || hex.EncodeToString(digest.Sum(nil)) != oid {
			return errors.New("workspace blob bytes could not be verified")
		}
		if delimiter, err := reader.ReadByte(); err != nil || delimiter != '\n' {
			return errors.New("workspace blob response has no separator")
		}
		remaining -= size
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		return errors.New("workspace blob response contains unexpected output")
	}
	return nil
}

func compareWorkspaceBlob(root *os.Root, path, mode, oid string, total *int64) error {
	lstat, err := root.Lstat(path)
	if err != nil || !lstat.Mode().IsRegular() {
		return errWorkspaceIndirect
	}
	file, err := root.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !os.SameFile(info, lstat) {
		return errWorkspaceIndirect
	}
	if info.Size() > maxWorkspaceBytes-*total {
		return errors.New("workspace inventory exceeds the byte limit")
	}
	if runtime.GOOS != "windows" && (info.Mode()&0100 != 0) != (mode == "100755") {
		return errWorkspaceChanged
	}
	digest := workspaceBlobHash(oid, info.Size())
	n, err := io.Copy(digest, io.LimitReader(file, info.Size()+1))
	if err != nil {
		return err
	}
	if n != info.Size() || hex.EncodeToString(digest.Sum(nil)) != oid {
		return errWorkspaceChanged
	}
	*total += n
	return nil
}

func workspaceBlobHash(oid string, size int64) hash.Hash {
	var digest hash.Hash = sha1.New()
	if len(oid) == 64 {
		digest = sha256.New()
	}
	fmt.Fprintf(digest, "blob %d\x00", size)
	return digest
}

var (
	errWorkspaceIndirect = errors.New("workspace contains an indirect or nonregular entry")
	errWorkspaceExtra    = errors.New("workspace contains paths outside its pinned tree")
	errWorkspaceChanged  = errors.New("workspace file bytes differ from the pinned tree")
)
