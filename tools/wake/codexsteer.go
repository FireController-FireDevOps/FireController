package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"
)

// errSteerUnknown means the chat may have received the text. Do not queue a duplicate.
var errSteerUnknown = errors.New("steer outcome unknown")

// errNotSteered means the chat is not running a turn on the shared Codex
// app-server, so the wake falls back to the queue.
var errNotSteered = errors.New("not steered")

// steerCodex adds the text to the thread's running turn (turn/steer) when the
// thread is loaded on the shared app-server and a turn is in progress. Any
// other state returns errNotSteered.
func steerCodex(ctx context.Context, socket, thread, text string) error {
	if _, err := os.Stat(socket); err != nil {
		return fmt.Errorf("%w: no shared Codex app-server", errNotSteered)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, socket)
	if err != nil {
		return err
	}
	defer rpc.Close()

	var loaded struct {
		Data []string `json:"data"`
	}
	if err := rpc.call("thread/loaded/list", map[string]any{}, &loaded); err != nil {
		return err
	}
	if !slices.Contains(loaded.Data, thread) {
		return fmt.Errorf("%w: chat is not open on the shared Codex app-server", errNotSteered)
	}
	var turns struct {
		Data []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"data"`
	}
	if err := rpc.call("thread/turns/list", map[string]any{"threadId": thread, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}, &turns); err != nil {
		return err
	}
	if len(turns.Data) == 0 || turns.Data[0].Status != "inProgress" {
		return fmt.Errorf("%w: chat is idle", errNotSteered)
	}
	params := map[string]any{
		"threadId":       thread,
		"expectedTurnId": turns.Data[0].ID,
		"input":          []map[string]any{{"type": "text", "text": text}},
	}
	if err := rpc.call("turn/steer", params, nil); err != nil {
		var refusal *rpcRejection
		if !errors.As(err, &refusal) {
			return fmt.Errorf("%w: %v", errSteerUnknown, err)
		}
		// A turn that ended in between, or a turn kind Codex will not steer
		// (such as a goal turn), still takes the wake through the queue.
		return fmt.Errorf("%w: turn/steer: %v", errNotSteered, err)
	}
	return nil
}
