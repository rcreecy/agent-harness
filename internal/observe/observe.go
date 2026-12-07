package observe

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const MaxHookBytes = 1 << 20

type Event struct {
	SchemaVersion int    `json:"schema_version"`
	InstanceID    string `json:"instance_id"`
	ProjectID     string `json:"project_id,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	EventName     string `json:"event_name"`
	TurnID        string `json:"turn_id,omitempty"`
	ToolUseID     string `json:"tool_use_id,omitempty"`
	AgentID       string `json:"agent_id,omitempty"`
	ReceivedAt    string `json:"received_at"`
	SourceVersion string `json:"source_version,omitempty"`
	DedupeKey     string `json:"dedupe_key"`
	Redaction     string `json:"redaction_status"`
	Coverage      string `json:"coverage"`
	PayloadDigest string `json:"payload_sha256"`
	PayloadBytes  int    `json:"payload_bytes"`
	Truncated     bool   `json:"truncated"`
	Unsupported   bool   `json:"unsupported"`
}

func Normalize(instanceID, projectID, sessionID, eventName, sourceVersion string, raw []byte, now time.Time) (Event, error) {
	e := Event{SchemaVersion: 1, InstanceID: instanceID, ProjectID: projectID, SessionID: sessionID, EventName: eventName, SourceVersion: sourceVersion, ReceivedAt: now.UTC().Format(time.RFC3339Nano), Redaction: "metadata_only", Coverage: "observed_metadata_only", PayloadBytes: len(raw)}
	sum := sha256.Sum256(raw)
	e.PayloadDigest = hex.EncodeToString(sum[:])
	keySum := sha256.Sum256([]byte(strings.Join([]string{eventName, instanceID, projectID, sessionID, e.PayloadDigest}, "|")))
	e.DedupeKey = hex.EncodeToString(keySum[:])
	if strings.TrimSpace(instanceID) == "" || strings.TrimSpace(eventName) == "" || !validField(instanceID, 128) || !validField(projectID, 128) || !validField(sessionID, 128) || !validField(eventName, 128) || !validField(sourceVersion, 256) {
		e.Unsupported = true
		e.Coverage = "rejected_metadata"
		return e, errors.New("instance and event name are required")
	}
	switch eventName {
	case "SessionStart", "SessionEnd", "PreToolUse", "PostToolUse", "Stop", "UserPromptSubmit", "ModelRequest", "ModelResponse":
	default:
		e.Unsupported = true
	}
	if len(raw) > MaxHookBytes {
		e.Truncated = true
		e.Unsupported = true
		e.Coverage = "rejected_payload"
		return e, fmt.Errorf("hook payload exceeds %d bytes", MaxHookBytes)
	}
	var fields map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &fields); err != nil {
			e.Unsupported = true
			e.Coverage = "rejected_payload"
			return e, errors.New("hook payload is not valid JSON")
		}
	}
	get := func(names ...string) (string, bool) {
		for _, n := range names {
			if v, ok := fields[n].(string); ok {
				if len(v) > 4096 {
					return "", true
				}
				return v, false
			}
		}
		return "", false
	}
	var metadataOverflow bool
	e.TurnID, metadataOverflow = get("turn_id", "turnId")
	var overflow bool
	e.ToolUseID, overflow = get("tool_use_id", "toolUseId")
	metadataOverflow = metadataOverflow || overflow
	e.AgentID, overflow = get("agent_id", "agentId")
	metadataOverflow = metadataOverflow || overflow
	key := strings.Join([]string{e.InstanceID, e.ProjectID, e.SessionID, e.EventName, e.TurnID, e.ToolUseID, e.AgentID, e.PayloadDigest}, "|")
	keySum = sha256.Sum256([]byte(key))
	e.DedupeKey = hex.EncodeToString(keySum[:])
	if metadataOverflow {
		e.Truncated = true
		e.Unsupported = true
		e.Coverage = "metadata_truncated"
		return e, errors.New("hook correlation metadata exceeds 4096 bytes")
	}
	return e, nil
}

func validField(value string, max int) bool {
	if value == "" {
		return true
	}
	if len(value) > max || strings.ContainsAny(value, "\r\n\\/\x00") {
		return false
	}
	return true
}
