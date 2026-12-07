package observe

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestNormalizeBoundsAndMetadata(t *testing.T) {
	e, err := Normalize("instance", "project", "session", "ToolUse", "codex-test", []byte(`{"turn_id":"turn-1","tool_use_id":"tool-1","secret":"omit"}`), time.Unix(0, 0))
	if err != nil {
		t.Fatal(err)
	}
	if e.PayloadBytes == 0 || e.PayloadDigest == "" || e.DedupeKey == "" || e.Redaction != "metadata_only" {
		t.Fatalf("incomplete event: %#v", e)
	}
	if e.TurnID != "turn-1" || e.ToolUseID != "tool-1" {
		t.Fatalf("correlation lost: %#v", e)
	}
	if strings.Contains(string(mustJSON(e)), "secret") {
		t.Fatal("raw payload leaked")
	}
}

func TestNormalizeRejectsMalformedAndOversize(t *testing.T) {
	if _, err := Normalize("i", "", "", "e", "", []byte("{"), time.Now()); err == nil {
		t.Fatal("malformed payload accepted")
	}
	if e, err := Normalize("i", "", "", "e", "", make([]byte, MaxHookBytes+1), time.Now()); err == nil || !e.Truncated || !e.Unsupported {
		t.Fatalf("oversize not marked: %#v %v", e, err)
	}
}

func TestUnknownEventIsMetadataOnly(t *testing.T) {
	e, err := Normalize("i", "", "", "FutureNativeEvent", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !e.Unsupported || e.Coverage != "observed_metadata_only" {
		t.Fatalf("unknown event was over-trusted: %#v", e)
	}
}

func TestDedupeIncludesEnrollmentScope(t *testing.T) {
	one, err := Normalize("instance", "project", "session-a", "PostToolUse", "test", []byte(`{"turn_id":"t"}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	two, err := Normalize("instance", "project", "session-b", "PostToolUse", "test", []byte(`{"turn_id":"t"}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if one.DedupeKey == two.DedupeKey {
		t.Fatal("different sessions collapsed into one dedupe key")
	}
}

func mustJSON(e Event) []byte { b, _ := json.Marshal(e); return b }
