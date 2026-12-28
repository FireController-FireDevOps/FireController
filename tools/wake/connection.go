package main

import (
	"context"
	"sync"
	"time"
)

// The service authenticates its stream heartbeat every 15s. Stop crediting
// continuity after two missed heartbeats, even if a dead transport is still
// blocked in a read. The client deliberately rotates a stream every 2m.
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
