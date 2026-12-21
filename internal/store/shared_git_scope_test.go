package store

import "testing"

func TestSharedGitScopePathOverlap(t *testing.T) {
	policy := committedArtifactPolicy{OpenEnded: &OpenEndedGitScope{Paths: []OpenEndedGitPath{{Path: "a.go"}, {Path: "docs/guide.md"}}}}
	for _, tc := range []struct{ peer, want string }{
		{"A.GO", "a.go"}, {"a.go/child", "a.go"}, {"a.go. ", "a.go"},
		{"DOCS", "docs/guide.md"}, {"docs/guide.md.bak", ""}, {"other.go", ""},
	} {
		if got := conflictingGitPath(policy, []string{tc.peer}); got != tc.want {
			t.Errorf("peer %q: got %q, want %q", tc.peer, got, tc.want)
		}
	}
}
