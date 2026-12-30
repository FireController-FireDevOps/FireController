package offsite

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// expiredCopies lists the owned copies no retention rule keeps, oldest first.
// The newest Keep copies stay, and so does the last copy of each of the newest
// KeepDaily UTC days and KeepWeekly ISO weeks that have one. Periods without a
// copy do not count, so an outage never ages out history. The last verified
// copy is always the newest.
func expiredCopies(state Status, c Config) []Receipt {
	owned := newestFirst(state)
	kept := make([]bool, len(owned))
	for i := range min(c.Keep, len(owned)) {
		kept[i] = true
	}
	keepPeriods := func(limit int, period func(time.Time) string) {
		seen := map[string]bool{}
		for i, r := range owned {
			key := period(snapshotTime(r))
			if seen[key] {
				continue
			}
			if len(seen) == limit {
				return
			}
			seen[key] = true
			kept[i] = true
		}
	}
	keepPeriods(c.KeepDaily, func(at time.Time) string { return at.Format(time.DateOnly) })
	keepPeriods(c.KeepWeekly, func(at time.Time) string {
		year, week := at.ISOWeek()
		return fmt.Sprintf("%d-%d", year, week)
	})
	var expired []Receipt
	for i := len(owned) - 1; i >= 0; i-- {
		if !kept[i] {
			expired = append(expired, owned[i])
		}
	}
	return expired
}

func snapshotTime(r Receipt) time.Time {
	at, _ := time.Parse(time.RFC3339Nano, r.SnapshotFinishedAt)
	return at.UTC()
}

// newestFirst orders the owned copies with the last verified one in front.
func newestFirst(state Status) []Receipt {
	owned := slices.Clone(state.Owned)
	sort.Slice(owned, func(i, j int) bool {
		a, b := owned[i], owned[j]
		// Protect the exact successful publication, including after equal-
		// sequence clock rollback. Older owned copies still use stable order.
		if state.LastSuccess != nil && (a == *state.LastSuccess || b == *state.LastSuccess) {
			return a == *state.LastSuccess && b != *state.LastSuccess
		}
		if a.EventSequence != b.EventSequence {
			return a.EventSequence > b.EventSequence
		}
		at, bt := snapshotTime(a), snapshotTime(b)
		if at.Equal(bt) {
			return a.ID > b.ID
		}
		return at.After(bt)
	})
	return owned
}
