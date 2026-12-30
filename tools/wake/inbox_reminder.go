package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const inboxReminderCheck = time.Minute

func inboxReminderKey(workerKey string) string { return "inbox-reminder/" + workerKey }

func (n *notifier) scheduleReminder(oldest time.Time, firstSeconds, everySeconds int) {
	first, every := (client.WakeInboxDigest{ReminderFirstSeconds: firstSeconds, ReminderEverySeconds: everySeconds}).ReminderCadence()
	n.mu.Lock()
	now := n.now()
	if n.pending.reminder || n.inFlight || !inbox.WakeReminderDue(now, oldest, n.lastReminder, first, every) {
		n.mu.Unlock()
		return
	}
	if n.pending.empty() {
		n.first, n.last = now, now
	}
	n.pending.reminder = true
	n.mu.Unlock()
	select {
	case n.kick <- struct{}{}:
	default:
	}
}

func (n *notifier) recordReminder() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lastReminder = n.now()
	n.saveReminderLocked()
}

// Only retry the checkpoint. The wake already went out.
func (n *notifier) saveReminderLocked() {
	n.reminderRetry = nil
	if n.state == nil {
		return
	}
	if err := n.state.replace(inboxReminderKey(n.worker.key), n.lastReminder.Format(time.RFC3339Nano)); err != nil {
		log.Printf("worker %s: reminder time not saved, retrying: %v", n.worker.name(), err)
		n.reminderRetry = time.After(inboxReminderCheck)
	}
}

func (n *notifier) readInbox(ctx context.Context) (client.WakeInboxDigest, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if n.inboxLookup != nil {
		return n.inboxLookup(ctx)
	}
	if c := n.worker.client.Load(); c != nil {
		return c.WakeInboxDigest(ctx)
	}
	return client.WakeInboxDigest{}, errInboxDisconnected
}

var errInboxDisconnected = errors.New("inbox connection unavailable")

func (n *notifier) watchInbox(ctx context.Context) {
	ticker := time.NewTicker(inboxReminderCheck)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			digest, err := n.readInbox(ctx)
			if err == nil && digest.Oldest != nil {
				oldest, _ := time.Parse(time.RFC3339Nano, digest.Oldest.CreatedAt)
				n.scheduleReminder(oldest, digest.ReminderFirstSeconds, digest.ReminderEverySeconds)
			}
		}
	}
}

// Refresh the digest at delivery, including after a quiet-hours or provider
// hold. An arrival already covered by a due digest satisfies the reminder too.
func (n *notifier) prepareWake(ctx context.Context, batch wakeBatch) (string, bool, error) {
	digest, err := n.readInbox(ctx)
	if err != nil {
		if !errors.Is(err, errInboxDisconnected) && ctx.Err() == nil {
			log.Printf("worker %s: inbox digest unreadable, wake held: %v", n.worker.name(), describe(err))
		}
		return "", false, err
	}
	now := n.now()
	var reminder bool
	if digest.Oldest != nil {
		oldest, _ := time.Parse(time.RFC3339Nano, digest.Oldest.CreatedAt)
		first, every := digest.ReminderCadence()
		reminder = inbox.WakeReminderDue(now, oldest, n.lastReminder, first, every)
	}
	if batch.jobs == 0 && (digest.Pending == 0 || batch.messages == 0 && !batch.retryInbox && !reminder) {
		return "", false, nil
	}
	return wakeText(n.worker, digest, batch.jobs, now), reminder, nil
}

func wakeText(w *Worker, digest client.WakeInboxDigest, jobs int, now time.Time) string {
	var message strings.Builder
	fmt.Fprintf(&message, "[FireController wake] %s. ", w.name())
	if jobs == 0 {
		message.WriteString("Check your inbox, ack what you handle.")
	} else {
		message.WriteString("Check inbox and active jobs, ack what you handle.")
		fmt.Fprintf(&message, "\n%d ready job", jobs)
		if jobs != 1 {
			message.WriteByte('s')
		}
	}
	summary := inbox.WakeDigest{Pending: digest.Pending, OverHour: digest.OverHour, OpenQuestions: digest.OpenQuestions, Branches: digest.Branches}
	if entry := digest.Oldest; entry != nil {
		oldest, _ := time.Parse(time.RFC3339Nano, entry.CreatedAt)
		summary.Oldest = &inbox.WakeDigestEntry{CreatedAt: oldest, Sender: entry.Sender, Preview: entry.Preview, Notices: entry.Notices}
	}
	message.WriteByte('\n')
	message.WriteString(summary.SummaryLine(now))
	for _, entry := range digest.Repeated {
		repeated := inbox.WakeDigestEntry{Sender: entry.Sender, Preview: entry.Preview, Notices: entry.Notices}
		message.WriteByte('\n')
		message.WriteString(repeated.PreviewLine())
	}
	return message.String()
}
