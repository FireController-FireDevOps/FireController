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
	key := lastChatKey(n.worker.key)
	project := key[:strings.LastIndexByte(key, '/')+1]
	n.state.mu.Lock()
	defer n.state.mu.Unlock()
	address := n.state.cursors[key]
	saved, target, _ := strings.Cut(address, " ")
	if saved != kind {
		return ""
	}
	// A chat may serve different projects. Within this project, do not
	// guess if it also took a wake for another worker.
	for other, value := range n.state.cursors {
		if other != key && strings.HasPrefix(other, project) && value == address {
			return ""
		}
	}
	return target
}

func (n *notifier) saveLastChat(location client.WakeLocation) {
	if n.state != nil && (location.Kind == "codex" || location.Kind == "claude") {
		n.state.set(lastChatKey(n.worker.key), location.Kind+" "+location.Target)
	}
}

// Revalidate the missing claim itself. The service cannot return the
// previous target for this generation, even when it was just a typo.
func (n *notifier) claimStillCurrent(ctx context.Context, missing client.WakeLocation) bool {
	if missing.Revision <= 0 || missing.WorkerID == "" {
		return false
	}
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if n.hostLookup != nil {
		current, err := n.hostLookup(check)
		return err == nil && check.Err() == nil && current.HostWake &&
			current.WorkerID == n.worker.id && current == missing
	}
	c := n.worker.client.Load()
	if c == nil || c.Identity().WorkerID != missing.WorkerID {
		return false
	}
	current, err := c.WakeLocation(check)
	return err == nil && check.Err() == nil && current == missing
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
	fallback := location
	fallback.Target = n.lastChat(location.Kind)
	available := (location.Kind == "codex" || location.Kind == "claude") &&
		strings.EqualFold(location.Host, n.config.Host) && fallback.Target != "" && fallback.Target != location.Target
	if available && n.usage != nil && fallback.Kind == "codex" {
		available = n.usage.admit(ctx, fallback.Target) == 0
	}
	if available && n.claimStillCurrent(ctx, location) && n.lastChat(location.Kind) == fallback.Target &&
		n.quietWait() == 0 && ctx.Err() == nil {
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
	n.missingRetry = nil
	if n.missingReported == location {
		return
	}
	// The wake itself may be done, so nothing else would report it. The
	// service drops a report for a claim that has changed since.
	retry := func() {
		n.missingOwed, n.missingOwedLast = location, last
		n.missingRetry = time.After(time.Minute)
	}
	c, worker := n.worker.reporter()
	if c == nil {
		retry() // not connected at the moment
		return
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	key := fmt.Sprintf("fc-wake-missing-chat-%d", time.Now().UnixNano())
	claim := client.WakeLocationClaim{Kind: location.Kind, Host: location.Host, Target: location.Target}
	if err := c.ReportMissingWakeChat(ctx, key, worker, claim, last); err != nil {
		log.Printf("worker %s: missing chat not reported: %s", n.worker.name(), describe(err))
		var refusal *client.Error
		if errors.As(err, &refusal) && permanentStatus(refusal.Status) {
			return // refused, such as for a retired worker
		}
		retry()
		return
	}
	n.missingReported = location
}
