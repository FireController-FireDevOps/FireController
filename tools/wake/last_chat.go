package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// errNoChat marks a claimed chat that does not exist on this machine, as after
// a mistyped ID. Only a new claim fixes it.
var errNoChat = errors.New("no such chat on this machine")

func lastChatKey(workerKey string) string { return "wake-chat/" + workerKey }

// lastChat is the chat of this kind that last took a wake here.
func (n *notifier) lastChat(kind string) string {
	if n.state == nil {
		return ""
	}
	saved, target, _ := strings.Cut(n.state.get(lastChatKey(n.worker.key)), " ")
	if saved != kind {
		return ""
	}
	return target
}

func (n *notifier) saveLastChat(location client.WakeLocation) {
	if n.state != nil && (location.Kind == "codex" || location.Kind == "claude") {
		n.state.set(lastChatKey(n.worker.key), location.Kind+" "+location.Target)
	}
}

// sendWake delivers to the claimed chat. When that chat does not exist, it
// tells the worker's coordinator and wakes the last chat that worked instead,
// with a note on how to correct the claim. It returns where the wake went.
func (n *notifier) sendWake(ctx context.Context, location client.WakeLocation, message string) (client.WakeLocation, error) {
	err := n.send(ctx, n.config, location, message)
	if !errors.Is(err, errNoChat) {
		return location, err
	}
	last := n.lastChat(location.Kind)
	if last == location.Target {
		last = "" // it worked once, but has since been deleted
	}
	n.reportMissingChat(ctx, location, last)
	if ctx.Err() != nil {
		return location, ctx.Err()
	}
	if last == "" || n.quietWait() > 0 {
		return location, err
	}
	log.Printf("worker %s: claimed %s chat %s does not exist here; waking its last working chat %s", n.worker.name(), location.Kind, location.Target, last)
	note := fmt.Sprintf("\nYour wake address is wrong: %s chat %s does not exist on %s. This chat is %s. Claim again with worker_wake_location_claim: kind %s, host %s, target %s.",
		location.Kind, location.Target, n.config.Host, last, location.Kind, n.config.Host, last)
	location.Target = last
	return location, n.send(ctx, n.config, location, message+note)
}

// reportMissingChat tells the coordinator once per claim. The service
// also keeps one notice per claim, so a helper restart does not repeat it.
func (n *notifier) reportMissingChat(parent context.Context, location client.WakeLocation, last string) {
	if n.missingReported == location {
		return
	}
	c, worker := n.worker.reporter()
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	key := fmt.Sprintf("fc-wake-missing-chat-%d", time.Now().UnixNano())
	claim := client.WakeLocationClaim{Kind: location.Kind, Host: location.Host, Target: location.Target}
	if err := c.ReportMissingWakeChat(ctx, key, worker, claim, last); err != nil {
		log.Printf("worker %s: missing chat not reported: %s", n.worker.name(), describe(err))
		return
	}
	n.missingReported = location
}
