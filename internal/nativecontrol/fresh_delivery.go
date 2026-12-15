package nativecontrol

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"agent-harness/internal/core"
)

// ResumeFreshSubmission rechecks the original unused thread and applies its
// original scoped policy in the first-turn request. The callback commits the
// claim and exact start intent before this function can send.
func ResumeFreshSubmission(ctx context.Context, socket, workspace, profile, thread string, writable bool, required core.ProfileRuntime,
	claim func() (outbox, directive string, err error),
) (TurnState, error) {
	if !validTurnIdentifier(thread) {
		return TurnState{}, errors.New("fresh allocation recovery requires an exact native thread")
	}
	if err := ValidateControlSocket(socket); err != nil {
		return TurnState{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		return TurnState{}, errors.New("fresh allocation recovery control socket unavailable")
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	home, err := client.initializeWithExperimental(true)
	if err != nil || !cleanLocalPath(home) || !sameLocalPath(home, profile) {
		return TurnState{}, errors.New("fresh allocation recovery runtime profile unconfirmed")
	}
	settings, reason := inspectMXCWorkspace(client, workspace)
	if reason != "" || settings.Provider != "" && settings.Provider != required.Provider {
		return TurnState{}, errors.New("fresh allocation recovery workspace policy or profile settings unconfirmed")
	}
	if err := checkUnusedFreshThread(client, workspace, thread); err != nil {
		return TurnState{}, err
	}
	if !checkWorkspaceHandoffTools(client, thread) {
		return TurnState{}, errors.New("fresh allocation recovery requires confirmed handoff tools")
	}
	checkProvider := func() error {
		var result struct {
			Thread struct {
				pausedThreadMetadata
				ModelProvider string `json:"modelProvider"`
			}
		}
		if err := client.call("thread/read", map[string]any{"threadId": thread, "includeTurns": false}, &result); err != nil ||
			!strings.EqualFold(result.Thread.ID, thread) || !result.Thread.matchesWorkspace(workspace) ||
			!result.Thread.isIdlePersistentThread() || result.Thread.ModelProvider != required.Provider {
			return errors.New("fresh allocation recovery cannot verify the original idle thread and provider")
		}
		return nil
	}
	if err := checkProvider(); err != nil {
		return TurnState{}, err
	}
	outbox, directive, err := claim()
	if err != nil {
		return TurnState{}, err
	}
	if err := checkUnusedFreshThread(client, workspace, thread); err != nil {
		return TurnState{}, err
	}
	if err := checkProvider(); err != nil {
		return TurnState{}, err
	}
	// The installed App Server cannot resume a thread without a materialized
	// conversation. Apply the bounded policies through turn/start itself.
	sandbox := map[string]any{"type": "readOnly", "networkAccess": false}
	if writable {
		sandbox = map[string]any{"type": "workspaceWrite", "networkAccess": false, "writableRoots": []string{workspace},
			"excludeTmpdirEnvVar": true, "excludeSlashTmp": true}
	}
	parameters := map[string]any{"cwd": workspace, "approvalPolicy": "on-request", "approvalsReviewer": "user",
		"sandboxPolicy": sandbox, "model": required.Model, "effort": required.ReasoningEffort}
	return startFreshTurn(client, thread, outbox, directive, parameters)
}

func checkUnusedFreshThread(client *rpcClient, workspace, thread string) error {
	view := inspectThread(client, workspace, thread)
	if view.State != Observed || view.Thread.Ephemeral || view.Thread.Status != "idle" || len(view.Thread.ActiveFlags) != 0 || view.Goal != nil {
		return errors.New("fresh allocation recovery requires the exact idle thread without a Goal")
	}
	turn, err := readLatestTurn(client, thread)
	if turn != nil || err != nil && !errors.Is(err, errUnmaterializedTurnList) || outstandingArchiveActivity(client, thread) != "" {
		return errors.New("fresh allocation recovery requires confirmed unused thread activity")
	}
	return nil
}

// StartFreshSubmission requests the first turn on the verified thread. The
// caller must persist the outbox before invoking native work.
func StartFreshSubmission(ctx context.Context, socket, workspace, profile, thread, outbox, directive string) (TurnState, error) {
	if !validTurnIdentifier(thread) || !validTurnIdentifier(outbox) || len(directive) == 0 || len(directive) > 2000 {
		return TurnState{}, errors.New("fresh submission requires an exact thread, outbox and bounded directive")
	}
	if err := ValidateControlSocket(socket); err != nil {
		return TurnState{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		return TurnState{}, errors.New("fresh submission control socket unavailable")
	}
	defer conn.CloseNow()
	client := newSocketRPC(ctx, conn)
	home, err := client.initialize()
	if err != nil {
		return TurnState{}, errors.New("fresh submission initialization unavailable")
	}
	if !cleanLocalPath(home) || !sameLocalPath(home, profile) || checkMXCWorkspace(client, workspace) != "" {
		return TurnState{}, errors.New("fresh submission runtime policy could not be reconfirmed")
	}
	view := inspectThread(client, workspace, thread)
	if view.State != Observed || view.Thread.Ephemeral || view.Thread.Status != "idle" || len(view.Thread.ActiveFlags) != 0 || view.Goal != nil {
		return TurnState{}, errors.New("fresh submission requires the exact idle thread without a Goal")
	}
	return startFreshTurn(client, thread, outbox, directive, nil)
}

func startFreshTurn(client *rpcClient, thread, outbox, directive string, parameters map[string]any) (TurnState, error) {
	if !validTurnIdentifier(outbox) || len(directive) == 0 || len(directive) > 2000 {
		return TurnState{}, errors.New("fresh first turn requires its exact outbox and bounded directive")
	}
	if parameters == nil {
		parameters = make(map[string]any, 3)
	}
	parameters["threadId"], parameters["clientUserMessageId"] = thread, outbox
	parameters["input"] = []map[string]any{{"type": "text", "text": directive, "text_elements": []any{}}}
	var response struct{ Turn TurnState }
	if err := client.call("turn/start", parameters, &response); err != nil ||
		!validTurnIdentifier(response.Turn.ID) {
		return TurnState{}, errors.New("fresh native turn start unconfirmed")
	}
	return response.Turn, nil
}

// InspectFreshSubmission looks only for the original first input. A missing
// or ambiguous history cannot establish that a native send had no effect.
func InspectFreshSubmission(ctx context.Context, socket, workspace, profile, thread, outbox, digest string) (TurnState, error) {
	if !validTurnIdentifier(thread) || !validTurnIdentifier(outbox) || len(digest) != 71 {
		return TurnState{}, errors.New("fresh recovery requires exact submission identifiers")
	}
	if err := ValidateControlSocket(socket); err != nil {
		return TurnState{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, inspectLimit)
	defer cancel()
	conn, err := dialControlSocket(ctx, socket)
	if err != nil {
		return TurnState{}, errors.New("fresh recovery control socket unavailable")
	}
	defer conn.CloseNow()
	return inspectFreshSubmission(newSocketRPC(ctx, conn), workspace, profile, thread, outbox, digest)
}

func inspectFreshSubmission(client *rpcClient, workspace, profile, thread, outbox, digest string) (TurnState, error) {
	home, err := client.initialize()
	if err != nil || !cleanLocalPath(home) || !sameLocalPath(home, profile) {
		return TurnState{}, errors.New("original fresh runtime profile unconfirmed")
	}
	observation := inspectThreadMetadata(client, workspace, thread)
	if observation.State != Observed || observation.Thread.Ephemeral {
		return TurnState{}, errors.New("original fresh thread and workspace unconfirmed")
	}
	var turns struct {
		Data       []TurnState `json:"data"`
		NextCursor *string     `json:"nextCursor"`
	}
	if err := client.call("thread/turns/list", map[string]any{
		"threadId": thread, "itemsView": "notLoaded", "limit": 2, "sortDirection": "asc",
	}, &turns); err != nil || len(turns.Data) != 1 || turns.NextCursor != nil || !validTurnIdentifier(turns.Data[0].ID) {
		return TurnState{}, errors.New("original fresh first turn is unavailable or ambiguous")
	}
	turn := turns.Data[0]
	switch turn.Status {
	case "inProgress", "completed", "interrupted", "failed":
	default:
		return TurnState{}, errors.New("original fresh turn status is unconfirmed")
	}
	var items struct {
		Data []struct {
			TurnID string `json:"turnId"`
			Item   struct {
				Type     string `json:"type"`
				ClientID string `json:"clientId"`
				Content  []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			} `json:"item"`
		} `json:"data"`
	}
	if err := client.call("thread/items/list", map[string]any{
		"threadId": thread, "turnId": turn.ID, "limit": 1, "sortDirection": "asc",
	}, &items); err != nil || len(items.Data) != 1 || items.Data[0].TurnID != turn.ID {
		return TurnState{}, errors.New("original fresh user input is unavailable")
	}
	item := items.Data[0].Item
	if item.Type != "userMessage" || item.ClientID != outbox || len(item.Content) != 1 || item.Content[0].Type != "text" ||
		fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(item.Content[0].Text))) != digest {
		return TurnState{}, errors.New("original fresh user input could not be correlated")
	}
	return turn, nil
}
