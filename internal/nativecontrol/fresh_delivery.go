package nativecontrol

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
)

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
	var response struct{ Turn TurnState }
	if err := client.call("turn/start", map[string]any{
		"threadId": thread, "clientUserMessageId": outbox,
		"input": []map[string]any{{"type": "text", "text": directive, "text_elements": []any{}}},
	}, &response); err != nil ||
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
