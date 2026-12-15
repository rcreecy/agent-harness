package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestOpenEndedGitMeasuresMultifileCandidateAndRejectsScopeDrift(t *testing.T) {
	git, repo, base := committedArtifactTestRepository(t)
	state := t.TempDir()
	worktree := filepath.Join(t.TempDir(), "scoped-writer")
	fixtureGitRun(t, git, repo, "worktree", "add", "--detach", worktree, base)
	w := store.Workspace{Directory: worktree, BaseRevision: base, AdminID: "scoped-writer"}
	g := committedArtifactGit{executable: git, root: repo}
	scope := store.OpenEndedGitScope{Version: 1, BaseRevision: base, MaxFiles: 2, MaxBytes: 4096,
		Paths:  []store.OpenEndedGitPath{{Path: "adder_test.go", Mode: "100644"}, {Path: "adder.go", Mode: "100644"}},
		Checks: []store.OpenEndedGitCheck{{ID: "add-signed", Requirement: "Adding negative and positive operands returns the correct sum."}}}
	contents := map[string]string{
		"adder.go":      "package calc\nfunc Add(a,b int) int { return a+b }\n",
		"adder_test.go": "package calc\nimport \"testing\"\nfunc TestAdd(t *testing.T) { if Add(-2,3)!=1 { t.Fatal(\"sum\") } }\n",
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(worktree, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range contents {
		write(path, content)
	}
	measured, err := g.buildOpenEndedGitCandidate(scope, w, state)
	if err != nil || measured.Revision == base || len(measured.Files) != 2 {
		t.Fatalf("candidate measurement: %+v, %v", measured, err)
	}
	if measured.Files[0].Path != "adder.go" {
		t.Fatalf("unstable order: %+v", measured.Files)
	}
	for _, file := range measured.Files {
		if file.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(contents[file.Path]))) || file.Mode != "100644" {
			t.Fatalf("incorrect measured file: %+v", file)
		}
	}
	if replay, err := g.measureOpenEndedCandidate(scope, measured.Revision); err != nil || store.Marshal(replay) != store.Marshal(measured) {
		t.Fatalf("exact replay changed the identity: %+v, %v", replay, err)
	}
	capture := store.WorkspaceArtifactCapture{
		Revision: measured.Revision, ScopeJSON: store.Marshal(scope), MeasurementJSON: store.Marshal(measured),
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(store.Marshal(measured)))),
	}
	combined, err := g.buildGitCandidate(measured.Revision, state, []artifactCandidateFile{
		{Path: "peer.txt", Mode: "100644", Content: []byte("unrelated exact change")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if observed, err := g.observeIntegratedCapture(combined, capture); err != nil || observed.Revision != combined || observed.SHA256 != capture.SHA256 {
		t.Fatalf("combined revision failed verification of both preserved files: %+v, %v", observed, err)
	}
	drifted, err := g.buildGitCandidate(combined, state, []artifactCandidateFile{
		{Path: "adder.go", Mode: "100644", Content: []byte("worker changed the reviewed bytes")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.observeIntegratedCapture(drifted, capture); err == nil {
		t.Fatal("combined revision verification accepted modified source bytes")
	}

	write("unexpected.txt", "outside scope")
	if _, err := g.buildOpenEndedGitCandidate(scope, w, state); err == nil {
		t.Fatal("captured an unauthorized file")
	}
	if err := os.Remove(filepath.Join(worktree, "unexpected.txt")); err != nil {
		t.Fatal(err)
	}
	write("verified artifact.txt", "unauthorized tracked modification")
	if _, err := g.buildOpenEndedGitCandidate(scope, w, state); err == nil {
		t.Fatal("captured around unauthorized tracked bytes")
	}
	write("verified artifact.txt", "committed result\n")
	if fixtureGitRun(t, git, worktree, "rev-parse", "HEAD") != base {
		t.Fatal("capture changed the writer's checkout")
	}
	restricted := scope
	restricted.MaxFiles = 1
	if _, err := g.measureOpenEndedCandidate(restricted, measured.Revision); err == nil {
		t.Fatal("measured excess changed paths")
	}
	restricted = scope
	restricted.MaxBytes = 1
	if _, err := g.measureOpenEndedCandidate(restricted, measured.Revision); err == nil {
		t.Fatal("measured excess bytes")
	}
	unauthorized, err := g.buildGitCandidate(base, state, []artifactCandidateFile{{Path: "adder.go", Mode: "100755", Content: []byte(contents["adder.go"])}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.measureOpenEndedCandidate(scope, unauthorized); err == nil || !strings.Contains(err.Error(), "mode") {
		t.Fatalf("wrong mode was not rejected: %v", err)
	}
}
