package nativecontrol

import (
	"context"
	"errors"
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
