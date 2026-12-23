package main

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/store"
)

const snapshotBytes = 64 << 20
const snapshotFiles = 4096

type snapshotEntry struct {
	path, oid, mode string
	size            int64
}

// Materialize raw, hash-checked Git blobs without checkout filters, hooks, a
// working index or Git administrative files in the verification environment.
func materializeIntegrationSnapshot(g committedArtifactGit, snapshot, revision string) error {
	entries, total, err := integrationSnapshotTree(g, revision)
	if err != nil || len(entries) == 0 {
		return errors.Join(errors.New("cannot materialize a bounded integration snapshot"), err)
	}
	var requests strings.Builder
	for _, entry := range entries {
		requests.WriteString(entry.oid + "\n")
	}
	root, err := os.OpenRoot(snapshot)
	if err != nil {
		return err
	}
	defer root.Close()
	_, err = g.scopedGitRead(g.root, "", "-", strings.NewReader(requests.String()), total+int64(len(entries))*128, func(in io.Reader) ([]byte, error) {
		out := bufio.NewReaderSize(in, 4096)
		for _, entry := range entries {
			if err := copySnapshotBlob(root, out, entry); err != nil {
				return nil, err
			}
		}
		if _, err := out.ReadByte(); !errors.Is(err, io.EOF) {
			return nil, errors.New("unexpected bytes after integration snapshot blobs")
		}
		return nil, nil
	}, "cat-file", "--batch")
	if err != nil {
		return err
	}
	return confirmIntegrationSnapshot(g, snapshot, revision)
}

func integrationSnapshotTree(g committedArtifactGit, revision string) ([]snapshotEntry, int64, error) {
	if !artifactGitOID.MatchString(revision) {
		return nil, 0, errors.New("snapshot requires an exact Git revision")
	}
	tree, err := g.workspaceGit(2<<20, "ls-tree", "-r", "-l", "-z", "--full-tree", revision)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	var entries []snapshotEntry
	seen := map[string]string{}
	for _, raw := range bytes.Split(tree, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		header, name, ok := bytes.Cut(raw, []byte{'\t'})
		fields := strings.Fields(string(header))
		if !ok || len(fields) != 4 || (fields[0] != "100644" && fields[0] != "100755") || fields[1] != "blob" ||
			len(fields[2]) != len(revision) || !artifactGitOID.MatchString(fields[2]) || !validSnapshotPath(string(name)) {
			return nil, 0, errors.New("integration snapshot requires portable regular Git files")
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || size < 0 || size > snapshotBytes-total || len(entries) >= snapshotFiles {
			return nil, 0, errors.New("integration snapshot exceeds its file or byte limit")
		}
		path := filepath.FromSlash(string(name))
		for current := path; current != "."; current = filepath.Dir(current) {
			key := strings.ToUpper(current)
			if prior, exists := seen[key]; exists && prior != current {
				return nil, 0, errors.New("integration snapshot contains case-ambiguous paths")
			}
			seen[key] = current
		}
		entries = append(entries, snapshotEntry{path: path, oid: fields[2], mode: fields[0], size: size})
		total += size
	}
	return entries, total, nil
}

func validSnapshotPath(path string) bool {
	if !utf8.ValidString(path) || len(path) > 220 || strings.ContainsAny(path, `\:<>"|?*~`) || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if !filepath.IsLocal(part) || part == "." || part == ".." || strings.TrimRight(part, " .") != part ||
			strings.EqualFold(part, ".git") || strings.EqualFold(part, ".codex") || strings.EqualFold(part, ".mcp.json") {
			return false
		}
	}
	return true
}

func copySnapshotBlob(root *os.Root, output *bufio.Reader, entry snapshotEntry) error {
	header, err := output.ReadSlice('\n')
	if err != nil || len(header) > 128 || string(header) != entry.oid+" blob "+strconv.FormatInt(entry.size, 10)+"\n" {
		return errors.New("unexpected integration snapshot blob header")
	}
	if err := root.MkdirAll(filepath.Dir(entry.path), 0700); err != nil {
		return err
	}
	file, err := root.OpenFile(entry.path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	digest := workspaceBlobHash(entry.oid, entry.size)
	_, copyErr := io.CopyN(io.MultiWriter(file, digest), output, entry.size)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != entry.oid {
		return errors.New("integration snapshot blob content does not match Git")
	}
	if delimiter, err := output.ReadByte(); err != nil || delimiter != '\n' {
		return errors.New("integration snapshot blob is not delimited")
	}
	return nil
}

func confirmIntegrationSnapshot(g committedArtifactGit, snapshot, revision string) error {
	disposition, err := compareWorkspaceFiles(g, store.Workspace{Directory: snapshot, BaseRevision: revision}, revision, false)
	if err != nil || disposition != "ELIGIBLE" {
		return errors.New("verification snapshot differs from the exact Git revision")
	}
	if _, err := os.Lstat(filepath.Join(snapshot, ".git")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("verification snapshot contains unexpected Git metadata")
	}
	return nil
}
