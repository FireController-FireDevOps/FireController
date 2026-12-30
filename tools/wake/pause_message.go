package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type pauseReader interface {
	WorkerPause(context.Context, ...string) (client.WorkerPause, error)
}

// pausesTold keeps the pause revision each worker's chat was last told about,
// so a replayed event doesn't tell it twice.
var pausesTold sync.Map

// deliverIfWorking hands the text to a chat that is in the middle of a turn and
// reports whether it did. It never starts a turn: a chat that is idle, or whose
// state this machine can't see, gets nothing.
func deliverIfWorking(ctx context.Context, config *Config, location client.WakeLocation, text string) (bool, error) {
	if !strings.EqualFold(location.Host, config.Host) {
		return false, nil
	}
	switch location.Kind {
	case "codex":
		err := steerCodex(ctx, codexControlSocket(), location.Target, text)
		if errors.Is(err, errNotSteered) {
			return false, nil
		}
		return err == nil, err
	case "claude":
		session, key, err := findClaudeSession(location.Target)
		if working, lookupErr := workingClaudeStatus(session.Status, err); !working {
			if lookupErr != nil && !errors.Is(lookupErr, errPermanent) {
				lookupErr = fmt.Errorf("%w: %w", errBeforeMessage, lookupErr)
			}
			return false, lookupErr
		}
		err = sendClaudeSession(ctx, session, key, text)
		return err == nil, err
	}
	return false, nil
}

func workingClaudeStatus(status string, err error) (bool, error) {
	if status == "" || status == "idle" {
		return false, nil
	}
	return err == nil, err
}

func pauseText(worker, reason string) string {
	text := fmt.Sprintf("[FireController] FireController is asking you to pause (worker %s). Please finish up what you're doing, note on your job where you got to, and stop. New messages will wait until you're resumed.", worker)
	if reason != "" {
		text += "\nReason: " + reason
	}
	return text
}

// askToPause tells a paused worker's chat to finish up, if it is working now.
// It skips the settle time, quiet hours and the least time between wakes, which
// exist to avoid starting chats.
func askToPause(ctx context.Context, config *Config, w *Worker, reader pauseReader, locate func(context.Context) (client.WakeLocation, error)) {
	for attempt := 1; ; attempt++ {
		told, err := tryAskToPause(ctx, config, w, reader, locate)
		if err == nil {
			if told {
				log.Printf("worker %s: paused, asked its working chat to finish up", w.name())
			} else {
				log.Printf("worker %s: paused, no working chat to tell", w.name())
			}
			return
		}
		if unconfirmed(err) {
			log.Printf("worker %s: pause notice delivery unconfirmed", w.name())
			return
		}
		if attempt == 3 {
			log.Printf("worker %s: paused, but its chat was not told: %s", w.name(), describe(err))
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func tryAskToPause(ctx context.Context, config *Config, w *Worker, reader pauseReader, locate func(context.Context) (client.WakeLocation, error)) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	id := w.key[strings.LastIndex(w.key, "/")+1:]
	pause, err := reader.WorkerPause(ctx, id)
	if err != nil || !pause.Paused {
		return false, err
	}
	if last, ok := pausesTold.Load(w.key); ok && last == pause.Revision {
		return false, nil
	}
	location, err := locate(ctx)
	if err != nil {
		return false, err
	}
	told, err := sendIfWorking(ctx, config, location, pauseText(w.name(), pause.Reason))
	if told {
		pausesTold.Store(w.key, pause.Revision)
	}
	return told, err
}

// sendIfWorking is replaced in tests.
var sendIfWorking = deliverIfWorking
