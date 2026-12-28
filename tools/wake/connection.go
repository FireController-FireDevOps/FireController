package main

import (
	"context"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// The service authenticates its stream heartbeat every 15s. Stop crediting
// continuity after two missed heartbeats, even if a dead transport is still
// blocked in a read.
const wakeProofGap = 30 * time.Second

type wakeConnection struct {
	mu          sync.Mutex
	since, last time.Time
	stream      context.Context
}

func (c *wakeConnection) observe(stream context.Context, now time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last.IsZero() || now.Sub(c.last) > wakeProofGap {
		c.since = now
	}
	c.last, c.stream = now, stream
}

func (c *wakeConnection) disconnected(planned bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stream = nil
	if !planned {
		c.since, c.last = time.Time{}, time.Time{}
	}
}

func (c *wakeConnection) settlement(now time.Time, duration time.Duration) (context.Context, context.CancelFunc, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stream == nil || c.stream.Err() != nil || c.last.IsZero() || now.Sub(c.last) > wakeProofGap || now.Sub(c.since) < duration {
		return nil, nil, false
	}
	// Cancel a pending local confirmation on disconnect or stale proof; a new
	// authenticated stream can retry the same trial without losing credit.
	live, cancel := context.WithDeadline(c.stream, c.last.Add(wakeProofGap))
	return live, cancel, true
}

func (c *wakeConnection) WakeObserved(ctx context.Context) { c.observe(ctx, time.Now()) }
func (c *wakeConnection) WakeDisconnected(planned bool)    { c.disconnected(planned) }

// One healthy listener proves the helper works. Never combine short-lived
// connections to different projects or workers into one continuous trial.
type wakeListeners struct {
	mu     sync.Mutex
	active map[*wakeConnection]struct{}
}

func (u *selfUpdate) watch(c *client.Client) (*client.Client, func()) {
	if u == nil || u.trialID == "" {
		return c, func() {}
	}
	proof := &wakeConnection{}
	l := &u.listeners
	l.mu.Lock()
	if l.active == nil {
		l.active = make(map[*wakeConnection]struct{})
	}
	l.active[proof] = struct{}{}
	l.mu.Unlock()
	return c.WithWakeStreamObserver(proof), func() {
		l.mu.Lock()
		delete(l.active, proof)
		l.mu.Unlock()
	}
}

func (l *wakeListeners) settlement(now time.Time, duration time.Duration) (context.Context, context.CancelFunc, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for proof := range l.active {
		if live, cancel, ok := proof.settlement(now, duration); ok {
			return live, cancel, true
		}
	}
	return nil, nil, false
}
