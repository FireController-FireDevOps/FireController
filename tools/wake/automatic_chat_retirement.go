package main

import (
	"context"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type automaticChatRetirementClient interface {
	TemporaryWorkerCandidates(context.Context, string, string) (client.Page[client.TemporaryWorkerCandidate], error)
	RetireIdleWorkerOnHost(context.Context, string, client.TemporaryWorkerCandidate) (bool, error)
}

// Poll both discovery and turn state on the host already trusted to manage
// this project. A server without the route can still archive manual retirements.
func checkTemporaryWorkerChats(ctx context.Context, service automaticChatRetirementClient, host string, idle func(context.Context, string) bool) error {
	cursor := ""
	for range 100 {
		page, err := service.TemporaryWorkerCandidates(ctx, host, cursor)
		if err != nil {
			var failure *client.Error
			if errors.As(err, &failure) && failure.Status == 404 {
				return nil
			}
			return err
		}
		for _, candidate := range page.Items {
			if err := retireIdleCodexChat(ctx, service, candidate, idle); err != nil {
				return err
			}
		}
		if !page.HasMore {
			return nil
		}
		cursor = page.Cursor
	}
	return errors.New("temporary worker inventory exceeds chat lifecycle budget")
}

func retireIdleCodexChat(ctx context.Context, service automaticChatRetirementClient, candidate client.TemporaryWorkerCandidate, idle func(context.Context, string) bool) error {
	unlock, err := lockCodexQueue(ctx, candidate.Target)
	if err != nil {
		return err
	}
	defer unlock()
	if !idle(ctx, candidate.Target) {
		return nil
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err = service.RetireIdleWorkerOnHost(call, core.NewID("automatic_retirement"), candidate)
	return err
}

func codexChatIdleForRetirement(ctx context.Context, thread string) bool {
	if waiting, err := codexWakeWaiting(ctx, thread); err != nil || waiting {
		return false
	}
	return observeCodexChatIdle(ctx, codexControlSocket(), thread)
}

func observeCodexChatIdle(ctx context.Context, socket, thread string) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rpc, err := dialAppServer(ctx, socket)
	if err != nil {
		return false
	}
	defer rpc.Close()

	var turns struct {
		Data []struct {
			Status string `json:"status"`
		} `json:"data"`
	}
	params := map[string]any{"threadId": thread, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded"}
	if err := rpc.call("thread/turns/list", params, &turns); err != nil || turns.Data == nil {
		return false
	}
	if len(turns.Data) == 0 {
		return true
	}
	switch turns.Data[0].Status {
	case "completed", "interrupted", "failed":
		return true
	}
	return false
}
