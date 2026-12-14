package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os/exec"
	"strings"
	"time"

	"github.com/benhook1013/FireController/internal/client"
)

type wakeService interface {
	HostWakeHead(context.Context, string) (string, error)
	StreamHostWake(context.Context, string, string, func(client.HostWakeAttentionPage) error) error
	RevalidateHostWake(context.Context, string, string, int64, int64) (client.HostWakeClaim, error)
}

// The service supplies metadata only. The process can never enqueue worker,
// provider, job or inbox text: this local prompt is fixed in the binary.
const wakePrompt = "[FireController wake] Check your bound worker's inbox and assigned jobs."

func codexQueueWake(ctx context.Context, target string) error {
	cmd := exec.CommandContext(ctx, "codex", "queue", "--thread", target, "--message", wakePrompt)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the authorized Codex chat could not take its wake: %w", err)
	}
	if _, err := loadCodexThread(ctx, codexControlSocket(), target); err != nil {
		return fmt.Errorf("wake queued; the existing Codex chat could not be resumed: %w", err)
	}
	return nil
}

func validTarget(target string) bool {
	if target == "" || len(target) > 200 || strings.HasPrefix(target, "-") {
		return false
	}
	for _, r := range target {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:", r)) {
			return false
		}
	}
	return true
}

func acceptPage(path string, state *wakeState, page client.HostWakeAttentionPage) error {
	next := wakeState{Cursor: page.NextCursor, Pending: maps.Clone(state.Pending)}
	for _, item := range page.Items {
		if old := next.Pending[item.WorkerID]; old.Sequence < item.Sequence {
			next.Pending[item.WorkerID] = item
		}
	}
	if len(next.Pending) > maxPending {
		return errors.New("local wake journal limit reached")
	}
	if err := writeState(path, next); err != nil {
		return err
	}
	*state = next
	return nil
}

func drain(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error) error {
	for worker, item := range state.Pending {
		if item.WorkerID != worker || !validTarget(item.Target) || item.ClaimGeneration < 1 || item.Sequence <= item.ClaimGeneration {
			return errors.New("invalid persisted wake item")
		}
		check, cancel := context.WithTimeout(ctx, 10*time.Second)
		current, err := fc.RevalidateHostWake(check, host, worker, item.ClaimGeneration, item.Sequence)
		cancel()
		if err != nil {
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != "wake_claim_unavailable" {
				return err
			}
		}
		next := wakeState{Cursor: state.Cursor, Pending: maps.Clone(state.Pending)}
		delete(next.Pending, worker)
		// The Codex queue does not expose an idempotency receipt. Persist
		// consumption before enqueue to avoid duplicate turns after a crash
		// at the queue boundary. The original inbox/job is never acknowledged.
		if errState := writeState(path, next); errState != nil {
			return errState
		}
		*state = next
		if err != nil {
			continue
		}
		if current.WorkerID != worker || current.ClaimGeneration != item.ClaimGeneration || current.Kind != "codex" || current.Target != item.Target || !validTarget(current.Target) {
			return errors.New("host response does not match the exact claim")
		}
		deliver, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = queue(deliver, current.Target)
		cancel()
		if err != nil {
			log.Printf("Codex wake delivery: %v", err)
		}
	}
	return nil
}

func follow(ctx context.Context, fc wakeService, host, path string, state *wakeState, queue func(context.Context, string) error) error {
	for ctx.Err() == nil {
		if state.Cursor == "" {
			read, cancel := context.WithTimeout(ctx, 10*time.Second)
			cursor, err := fc.HostWakeHead(read, host)
			cancel()
			if err != nil {
				return err
			}
			if err = acceptPage(path, state, client.HostWakeAttentionPage{NextCursor: cursor}); err != nil {
				return err
			}
		}
		if err := drain(ctx, fc, host, path, state, queue); err != nil {
			return err
		}
		err := fc.StreamHostWake(ctx, host, state.Cursor, func(page client.HostWakeAttentionPage) error {
			if err := acceptPage(path, state, page); err != nil {
				return err
			}
			if page.HasMore {
				return nil
			} // coalesce across one bounded replay burst
			return drain(ctx, fc, host, path, state, queue)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var failure *client.Error
		if errors.As(err, &failure) {
			if failure.Code == "wake_cursor_unavailable" || failure.Code == "resync_required" {
				if err = acceptPage(path, state, client.HostWakeAttentionPage{}); err != nil {
					return err
				}
				continue
			}
			if failure.Status == 401 || failure.Status == 403 || failure.Status == 404 {
				return err
			}
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return ctx.Err()
}
