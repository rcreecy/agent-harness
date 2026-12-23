package activation

import (
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestFreshReceiptDirectiveFitsOriginalNativeLimit(t *testing.T) {
	project, outbox := core.NewID(), core.NewID()
	assignment := core.Assignment{ID: core.NewID(), TaskID: core.NewID(), SessionID: core.NewID(), Generation: 2}
	for _, strategy := range []string{"GIT_WORKTREE", "ARTIFACT_DIRECTORY", "READ_ONLY_SNAPSHOT"} {
		directive := renderFreshTaskDirective(project, assignment, outbox, strings.Repeat("x", 500), strategy, false)
		if len(directive) > 2000 || !strings.Contains(directive, "wait_for_receipt") {
			t.Fatalf("invalid %s directive (%d bytes): %s", strategy, len(directive), directive)
		}
	}
	const prefix, suffix = `{"fixture.go":"`, `"}`
	packet := prefix + strings.Repeat("x", 1500-len(prefix)-len(suffix)) + suffix
	compact := renderFreshTaskDirective(project, assignment, outbox, "", "READ_ONLY_SNAPSHOT", true)
	complete := compact + "\nRead-only Git files (JSON): " + packet
	if len(complete) > 2000 || !strings.Contains(compact, `wait_for_receipt="true"`) ||
		!strings.Contains(compact, "No commands") || !strings.Contains(compact, "task_complete_native_handoff") {
		t.Fatalf("bounded final access retry failed (%d bytes): %s", len(complete), compact)
	}
}
