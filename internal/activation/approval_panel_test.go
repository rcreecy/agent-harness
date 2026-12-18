package activation

import (
	"bytes"
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestApprovalPanelEscapesUntrustedLabelsAndContainsNoAction(t *testing.T) {
	view := ApprovalInbox{ProjectID: "project", MissionID: "mission", GrantVersion: 1, Action: "Review using the official Codex client.", Waits: []ApprovalWait{{Role: `<script>alert(1)</script>`, TaskID: `<img src=x onerror=alert(1)>`, Profile: store.AgentDefinitionRef{Name: "reviewer", Version: 1}, Status: "NATIVE_CLIENT_REQUIRED"}}}
	var out bytes.Buffer
	if err := RenderApprovalPanel(&out, view); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if strings.Contains(html, "<script>") || strings.Contains(html, "<img ") || strings.Contains(html, "<form") || strings.Contains(html, "<button") || !strings.Contains(html, "&lt;script&gt;") || !strings.Contains(html, "official Codex client") {
		t.Fatal("approval panel is not passive or escaped")
	}
}
