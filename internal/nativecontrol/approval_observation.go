package nativecontrol

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ApprovalObserver is a receive-only decoder for isolated App Server streams.
// It has no connection, subscription, response, or native authority operation.
// Live attachment is deliberately deferred until the installed protocol is qualified.
type ApprovalObserver struct{ scanner *bufio.Scanner }

const maxApprovalFrameBytes = 64 << 10

var approvalIdentifier = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// ApprovalFrame contains correlation metadata and digests only. Native content
// stays on the input side; this type cannot expose a command or patch to MCP.
type ApprovalFrame struct {
	Event, Category, RequestID, ThreadID, TurnID, ItemID, ApprovalID string
	PayloadSHA256, EnvelopeSHA256                                    string
	StartedAtMS                                                      int64
	CommandAndCWDPresent                                             bool
}

func NewApprovalObserver(in io.Reader) *ApprovalObserver {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), maxApprovalFrameBytes)
	return &ApprovalObserver{scanner: scanner}
}

func (o *ApprovalObserver) Next() (ApprovalFrame, error) {
	if !o.scanner.Scan() {
		if o.scanner.Err() != nil {
			return ApprovalFrame{}, errors.New("approval frame exceeded the read boundary or stream failed")
		}
		return ApprovalFrame{}, io.EOF
	}
	return decodeApprovalFrame(o.scanner.Bytes())
}

func approvalDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func decodeApprovalFrame(raw []byte) (ApprovalFrame, error) {
	bad := errors.New("invalid or ambiguous approval frame")
	if len(raw) == 0 || len(raw) >= maxApprovalFrameBytes || !utf8.Valid(raw) {
		return ApprovalFrame{}, bad
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := uniqueApprovalJSON(decoder, 0)
	if err != nil {
		return ApprovalFrame{}, bad
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ApprovalFrame{}, bad
	}
	envelope, ok := value.(map[string]any)
	if !ok {
		return ApprovalFrame{}, bad
	}
	if version, present := envelope["jsonrpc"]; present && version != "2.0" {
		return ApprovalFrame{}, bad
	}
	method, hasMethod := envelope["method"].(string)
	if !hasMethod {
		return ApprovalFrame{Event: "OTHER"}, nil
	}
	if _, ok := envelope["result"]; ok {
		return ApprovalFrame{}, bad
	}
	if _, ok := envelope["error"]; ok {
		return ApprovalFrame{}, bad
	}
	params, _ := envelope["params"].(map[string]any)
	frame := ApprovalFrame{Event: "OTHER"}
	id, hasID := envelope["id"]
	if hasID {
		frame.Event = "REQUEST_OBSERVED"
		frame.RequestID, err = typedApprovalID(id)
		if err != nil {
			return ApprovalFrame{}, bad
		}
		switch method {
		case "item/commandExecution/requestApproval":
			frame.Category = "COMMAND"
		case "item/fileChange/requestApproval":
			frame.Category = "FILE_CHANGE"
		default:
			frame.Category = "UNSUPPORTED"
		}
	} else if method == "serverRequest/resolved" {
		frame.Event = "RESOLVED_OBSERVED"
		for key := range params {
			if key != "threadId" && key != "requestId" {
				return ApprovalFrame{}, bad
			}
		}
		frame.RequestID, err = typedApprovalID(params["requestId"])
		if err != nil {
			return ApprovalFrame{}, bad
		}
	} else if method == "item/started" || method == "item/fileChange/patchUpdated" || method == "item/completed" {
		frame.Event = "ITEM_OBSERVED"
	} else {
		return frame, nil
	}
	if params == nil {
		return ApprovalFrame{}, bad
	}
	frame.ThreadID, _ = params["threadId"].(string)
	frame.TurnID, _ = params["turnId"].(string)
	frame.ItemID, _ = params["itemId"].(string)
	frame.ApprovalID, _ = params["approvalId"].(string)
	for _, field := range []string{"turnId", "itemId", "approvalId"} {
		if value := params[field]; value != nil {
			if _, ok := value.(string); !ok {
				return ApprovalFrame{}, bad
			}
		}
	}
	if frame.Event == "ITEM_OBSERVED" {
		if item, ok := params["item"].(map[string]any); ok {
			frame.ItemID, _ = item["id"].(string)
			if item["type"] == "fileChange" {
				frame.Category = "FILE_CHANGE"
			}
		}
	}
	if !approvalIdentifier.MatchString(frame.ThreadID) {
		return ApprovalFrame{}, bad
	}
	for _, id := range []string{frame.TurnID, frame.ItemID, frame.ApprovalID} {
		if id != "" && !approvalIdentifier.MatchString(id) {
			return ApprovalFrame{}, bad
		}
	}
	if frame.Event == "REQUEST_OBSERVED" {
		if frame.TurnID == "" || frame.ItemID == "" {
			frame.Category = "UNSUPPORTED"
		}
		if number, ok := params["startedAtMs"].(json.Number); ok {
			frame.StartedAtMS, _ = number.Int64()
		}
		if frame.StartedAtMS <= 0 {
			frame.Category = "UNSUPPORTED"
		}
		if frame.Category == "COMMAND" {
			kind, _ := params["kind"].(string)
			command, commandOK := params["command"].(string)
			cwd, cwdOK := params["cwd"].(string)
			frame.CommandAndCWDPresent = kind == "command" && commandOK && cwdOK && strings.TrimSpace(command) != "" && strings.TrimSpace(cwd) != ""
			for _, field := range []string{"additionalPermissions", "networkApprovalContext", "proposedExecpolicyAmendment", "proposedNetworkPolicyAmendments", "availableDecisions"} {
				if params[field] != nil {
					frame.Category = "UNSUPPORTED"
				}
			}
			for key := range params {
				switch key {
				case "threadId", "turnId", "itemId", "startedAtMs", "approvalId", "kind", "environmentId", "reason", "command", "cwd", "commandActions", "additionalPermissions", "networkApprovalContext", "proposedExecpolicyAmendment", "proposedNetworkPolicyAmendments", "availableDecisions":
				default:
					frame.Category = "UNSUPPORTED"
				}
			}
			if !frame.CommandAndCWDPresent {
				frame.Category = "UNSUPPORTED"
			}
		}
		if frame.Category == "FILE_CHANGE" {
			// The request alone omits the proposed patch. Never infer it from a previous item.
			for key := range params {
				switch key {
				case "threadId", "turnId", "itemId", "startedAtMs", "reason", "grantRoot":
				default:
					frame.Category = "UNSUPPORTED"
				}
			}
			if params["grantRoot"] != nil {
				frame.Category = "UNSUPPORTED"
			}
		}
		if frame.Category == "UNSUPPORTED" {
			frame.CommandAndCWDPresent = false
		}
	}
	canonical, err := json.Marshal(params)
	if err != nil {
		return ApprovalFrame{}, bad
	}
	frame.PayloadSHA256, frame.EnvelopeSHA256 = approvalDigest(canonical), approvalDigest(raw)
	return frame, nil
}

func typedApprovalID(id any) (string, error) {
	switch value := id.(type) {
	case string:
		if approvalIdentifier.MatchString(value) {
			return strconv.Quote(value), nil
		}
	case json.Number:
		if n, err := value.Int64(); err == nil {
			return strconv.FormatInt(n, 10), nil
		}
	}
	return "", errors.New("unsupported native request identity")
}

// Reject duplicate keys (including nested ones) instead of accepting a last
// value that may differ from what another parser or native client displays.
func uniqueApprovalJSON(decoder *json.Decoder, depth int) (any, error) {
	if depth > 16 {
		return nil, errors.New("approval frame nesting exceeds limit")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		object := map[string]any{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			key, ok := keyToken.(string)
			if err != nil || !ok || strings.ContainsRune(key, utf8.RuneError) {
				return nil, errors.New("invalid object key")
			}
			if _, exists := object[key]; exists {
				return nil, errors.New("duplicate object key")
			}
			value, err := uniqueApprovalJSON(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			object[key] = value
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
			return nil, errors.New("invalid object boundary")
		}
		return object, nil
	case json.Delim('['):
		array := []any{}
		for decoder.More() {
			value, err := uniqueApprovalJSON(decoder, depth+1)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		if end, err := decoder.Token(); err != nil || end != json.Delim(']') {
			return nil, errors.New("invalid array boundary")
		}
		return array, nil
	case json.Delim('}'), json.Delim(']'):
		return nil, errors.New("unexpected delimiter")
	default:
		if value, ok := token.(string); ok && strings.ContainsRune(value, utf8.RuneError) {
			return nil, errors.New("invalid Unicode in approval frame")
		}
		return token, nil
	}
}
