package client

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
)

func preparedMessageTime(value string) (time.Time, bool) {
	at, err := time.Parse(time.RFC3339Nano, value)
	return at, len(value) <= 64 && err == nil && (!at.IsZero() || preparedMessageFraction(value) != "")
}

// preparedMessageFraction retains digits beyond Go's nanosecond precision.
func preparedMessageFraction(raw string) string {
	i := strings.IndexAny(raw, ".,")
	if i < 0 {
		return ""
	}
	end := i + 1
	for end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
		end++
	}
	return strings.TrimRight(raw[i+1:end], "0")
}

// time.Parse retains only nanoseconds. A tie still needs the full fraction of
// the original spelling, compared as digits with insignificant zeroes removed.
func preparedMessageBefore(a time.Time, rawA string, b time.Time, rawB string) bool {
	if !a.Equal(b) {
		return a.Before(b)
	}
	return preparedMessageFraction(rawA) < preparedMessageFraction(rawB)
}

// Check bounded local message facts before credentials or transport. Resolving
// source parents and current workers remains the destination's responsibility.
func validPreparedMessages(items []coordimportmodel.PreparedMessage) bool {
	keys := map[string]bool{}
	key := func(s string) bool { return len(s) <= 200 && utf8.ValidString(s) && strings.TrimSpace(s) != "" }
	at := preparedMessageTime
	for _, m := range items {
		if !key(m.SourceKey) || keys[m.SourceKey] || m.ReplyToSourceKey != "" && (!key(m.ReplyToSourceKey) || m.ReplyToSourceKey == m.SourceKey) || !validID(m.SenderWorkerID) || !validID(m.RecipientWorkerID) || !utf8.ValidString(m.Body) || strings.TrimSpace(m.Body) == "" || len(m.Body) > 16<<10 {
			return false
		}
		keys[m.SourceKey] = true
		created, ok := at(m.CreatedAt)
		if !ok {
			return false
		}
		var seen time.Time
		if m.SeenAt != "" {
			seen, ok = at(m.SeenAt)
			if !ok || preparedMessageBefore(seen, m.SeenAt, created, m.CreatedAt) {
				return false
			}
		}
		if m.AcknowledgedAt != "" {
			ack, valid := at(m.AcknowledgedAt)
			if !valid || m.SeenAt == "" || preparedMessageBefore(ack, m.AcknowledgedAt, seen, m.SeenAt) {
				return false
			}
		}
	}
	return true
}
