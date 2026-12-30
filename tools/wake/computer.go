package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// How often the helper sends a reading: often enough while the computer is
// short to see it recover, and rarely otherwise.
const (
	computerEvery      = time.Minute
	computerEveryTight = 15 * time.Second
	// Between readings it looks at the stall alone, which costs almost nothing.
	// On 24 Dec 2026 a PC went from 1% to 13% stalled in 20 seconds and then
	// froze, so a rising stall can't wait for the next minute.
	computerPeek = 5 * time.Second
	risingStall  = 5 // percent of the last 10 seconds
)

var errNoReading = errors.New("this system gives no memory reading")

type computerService interface {
	ReportComputer(context.Context, computers.Report) (computers.Order, error)
}

// computerSample is one reading, with each group's running count of limit hits.
type computerSample struct {
	claude  *computers.ClaudeUsage
	reading computers.Reading
	hits    map[string]int64
}

// computerSource takes readings. rising reports a stall that has just begun.
type computerSource interface {
	read() (computerSample, error)
	rising() bool
}

func (c *Config) usageRoutine(target string) string {
	switch {
	case len(c.RoutineRuns) == 0:
		return ""
	case len(c.RoutineTokens) == 0 && c.storedPrompt("*"):
		return "*"
	case c.storedPrompt(target):
		return target
	default:
		return "?"
	}
}

// followComputer sends this computer's readings to one project and passes on
// what FireController asks. It never stops a program. A helper told to stop
// says goodbye, so that a normal shutdown doesn't look like a freeze.
func followComputer(root, ctx context.Context, config *Config, project string, service computerService, source computerSource) {
	last := map[string]int64{}
	answers := []computers.Answer{}
	var sentUsage *usageSample
	var routine string
	report := func(ctx context.Context, stopping bool) (computers.Order, error) {
		taken, err := source.read()
		if err != nil {
			return computers.Order{}, err
		}
		for i := range taken.reading.Groups {
			group := &taken.reading.Groups[i]
			if before, seen := last[group.Name]; seen {
				group.LimitHits = max(0, taken.hits[group.Name]-before)
			}
		}
		payload := computers.Report{Claude: taken.claude, Host: config.Host, Reading: taken.reading, Stopping: stopping, Answers: answers}
		if codexUsageGate != nil {
			sentUsage = codexUsageGate.reporter.attach(&payload)
		}
		if local, ok := source.(interface {
			expectedResets(*computers.Report, *usageSample, int64)
		}); ok {
			local.expectedResets(&payload, sentUsage, time.Now().Unix())
		}
		if payload.Codex != nil {
			payload.UsageRoutine = config.usageRoutine(routine)
		}
		order, err := service.ReportComputer(ctx, payload)
		if err == nil {
			last, answers = taken.hits, []computers.Answer{}
			if payload.UsageRoutine != "" {
				routine = order.UsageRoutine
			}
		}
		return order, err
	}
	failing := false
	for ctx.Err() == nil {
		wait := computerEvery
		order, err := report(ctx, false)
		var refusal *client.Error
		switch {
		case ctx.Err() != nil:
		case errors.Is(err, errNoReading):
			log.Printf("computer health: %s", err)
			return
		case err != nil:
			if !failing {
				log.Printf("computer health for project %s: %s (still trying)", project, describe(err))
			}
			failing = true
			if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound {
				wait = 5 * time.Minute // a server from before computer health
			}
		default:
			failing = false
			if order.State != computers.OK {
				wait = computerEveryTight
			}
			if len(order.Asks) > 0 {
				answers = passOnAsks(ctx, config, order.Asks)
				wait = computerEveryTight
			}
		}
		if !waitForReading(ctx, wait, source, sentUsage, err == nil) {
			break
		}
	}
	if root.Err() != nil {
		goodbye, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := report(goodbye, true); err != nil {
			log.Printf("computer health for project %s: could not say this helper is stopping: %s", project, describe(err))
		}
	}
}

// Bring a report forward on a fresh usage reading, including early recovery.
// Leave failed reports on the normal retry schedule.
func waitForReading(ctx context.Context, wait time.Duration, source computerSource, sentUsage *usageSample, reported bool) bool {
	for waited := time.Duration(0); waited < wait; waited += computerPeek {
		if !hostWakeWait(ctx, computerPeek) {
			return false
		}
		if reported && codexUsageGate != nil && codexUsageGate.reporter.latest.Load() != sentUsage {
			break
		}
		if reported && wait == computerEvery && waited+computerPeek >= computerEveryTight && source.rising() {
			break
		}
	}
	return ctx.Err() == nil
}

// passOnAsks tells the chats that are working. An idle chat is not started.
func passOnAsks(ctx context.Context, config *Config, asks []computers.Ask) []computers.Answer {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := activity.RLock(ctx); err != nil {
		return []computers.Answer{}
	}
	defer activity.RUnlock()
	answers := make([]computers.Answer, len(asks))
	var wg sync.WaitGroup
	for i, ask := range asks {
		wg.Go(func() {
			told, err := sendIfWorking(ctx, config, client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: ask.ChatKind, Host: config.Host, Target: ask.ChatID}}, ask.Text)
			if err != nil {
				log.Printf("computer health: %s chat %s was not told: %s", ask.ChatKind, ask.ChatID, describe(err))
				// The server removes every answered ask. Leave it pending only
				// when we know the message could not have reached the chat.
				if errors.Is(err, errBeforeMessage) || (ask.ChatKind == "codex" && !errors.Is(err, errSteerUnknown) && !permanent(err)) {
					return
				}
			}
			answers[i] = computers.Answer{ID: ask.ID, Told: told}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(answers, func(a computers.Answer) bool { return a.ID == "" })
}
