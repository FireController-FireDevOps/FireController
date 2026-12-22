package offsite

import (
	"fmt"
	"testing"
	"time"
)

func TestExpiredCopiesKeepsRecentDailyAndWeeklyHistory(t *testing.T) {
	c := Config{Keep: 8, KeepDaily: 14, KeepWeekly: 8}
	var state Status
	owned := map[string]Receipt{}
	start := time.Date(2026, 9, 1, 0, 30, 0, 0, time.UTC)
	// A copy every hour for 100 days, except one ten-day outage.
	for i := range 100 * 24 {
		at := start.Add(time.Duration(i) * time.Hour)
		if day := i / 24; day >= 60 && day < 70 {
			continue
		}
		r := Receipt{ID: fmt.Sprintf("backup_%032x", i), EventSequence: int64(i), SnapshotFinishedAt: at.Format(time.RFC3339Nano)}
		owned[r.ID] = r
		state.Owned = append(state.Owned, r)
		state.LastSuccess = &r
		for _, old := range expiredCopies(state, c) {
			delete(owned, old.ID)
		}
		state.Owned = state.Owned[:0]
		for _, kept := range owned {
			state.Owned = append(state.Owned, kept)
		}
		if len(owned) > c.Keep+c.KeepDaily+c.KeepWeekly {
			t.Fatal("retention is unbounded", len(owned))
		}
	}
	end := start.Add((100*24 - 1) * time.Hour)
	oldest, days := end, map[string]bool{}
	for _, r := range owned {
		at := snapshotTime(r)
		days[at.Format(time.DateOnly)] = true
		if at.Before(oldest) {
			oldest = at
		}
	}
	for i := range 14 {
		if day := end.AddDate(0, 0, -i).Format(time.DateOnly); !days[day] {
			t.Fatal("missing a daily copy", day)
		}
	}
	// Eight weeks that have a copy reach past the outage.
	if reach := end.Sub(oldest); reach < 49*24*time.Hour {
		t.Fatal("weekly history is too short", reach)
	}
	for i := range c.Keep {
		if _, ok := owned[fmt.Sprintf("backup_%032x", 100*24-1-i)]; !ok {
			t.Fatal("missing a recent copy", i)
		}
	}
}

func TestExpiredCopiesCountsOnlyNewestWithoutTiers(t *testing.T) {
	state := Status{}
	for i := range 5 {
		r := Receipt{ID: fmt.Sprintf("backup_%032x", i), EventSequence: int64(i), SnapshotFinishedAt: time.Date(2026, 12, 1+i, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)}
		state.Owned, state.LastSuccess = append(state.Owned, r), &r
	}
	expired := expiredCopies(state, Config{Keep: 2})
	if len(expired) != 3 || expired[0] != state.Owned[0] || expired[2] != state.Owned[2] {
		t.Fatal("plain count retention changed", expired)
	}
}

func TestOffsitePruneRemovesOnlyExpiredCopiesFromTheRemote(t *testing.T) {
	f := newFixture(t)
	f.c.Keep, f.c.KeepDaily = 1, 2
	remote := memory()
	var ids []string
	for range 3 {
		ids = append(ids, f.bundle(t).ID)
		if _, err := push(t.Context(), f.c, remote); err != nil {
			t.Fatal(err)
		}
	}
	// All three are from today, so the day's last copy is also the newest.
	held := state(t, f.c)
	if len(held.Owned) != 1 || held.Owned[0].ID != ids[2] || held.RetentionReason != "" {
		t.Fatal("same-day copies were not pruned to the newest", held)
	}
	for i, id := range ids {
		_, stored := remote.files[f.c.Remote+"/"+f.c.InstanceID+"/"+id+"/archive.tar.gz"]
		if stored != (i == 2) {
			t.Fatal("remote retention differs from the ledger", id, stored)
		}
	}
}
