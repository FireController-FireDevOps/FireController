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

// A saved chat is only a hint. Only the service lookup bound to this worker
// and attention can confirm the destination. A profile read is not approval.
func (n *notifier) approvedLastChat(ctx context.Context, missing client.WakeLocation) (client.WakeLocation, bool) {
	last := n.lastChat(missing.Kind)
	if last == "" || last == missing.Target || n.hostLookup == nil || n.worker.id == "" ||
		(missing.Kind != "codex" && missing.Kind != "claude") ||
		!strings.EqualFold(missing.Host, n.config.Host) || ctx.Err() != nil {
		return client.WakeLocation{}, false
	}
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	current, err := n.hostLookup(check)
	return current, err == nil && check.Err() == nil && current.HostWake && current.Revision > 0 &&
		current.WorkerID == n.worker.id && current.Kind == missing.Kind &&
		strings.EqualFold(current.Host, missing.Host) && current.Target == last
}

// sendWake returns the actual destination on success. Keep the original
// missing claim for the next attempt unless an approved fallback succeeds.
func (n *notifier) sendWake(ctx context.Context, location client.WakeLocation, message string) (client.WakeLocation, error) {
	err := n.send(ctx, n.config, location, message)
	if !errors.Is(err, errNoChat) {
		return location, err
	}
	if ctx.Err() != nil {
		return location, ctx.Err()
	}
	fallback, approved := n.approvedLastChat(ctx, location)
	if approved && n.usage != nil && fallback.Kind == "codex" {
		// Admission can wait on other work. Recheck before sending.
		approved = n.usage.admit(ctx, fallback.Target) == 0
		if approved {
			current, ok := n.approvedLastChat(ctx, location)
			approved = ok && current == fallback
		}
	}
	if approved && n.quietWait() == 0 && ctx.Err() == nil {
		note := fmt.Sprintf("\nYour wake address is wrong: %s chat %s does not exist on %s. This chat is %s. Claim again with worker_wake_location_claim: kind %s, host %s, target %s.",
			location.Kind, location.Target, n.config.Host, fallback.Target, location.Kind, n.config.Host, fallback.Target)
		if sendErr := n.send(ctx, n.config, fallback, message+note); sendErr == nil {
			n.reportMissingChat(ctx, location, fallback.Target)
			return fallback, nil
		}
	}
	n.reportMissingChat(ctx, location, "")
	if ctx.Err() != nil {
		return location, ctx.Err()
	}
	return location, err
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
