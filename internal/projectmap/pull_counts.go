package projectmap

import (
	"context"
	"sync"
	"time"
)

const (
	pullsFresh = time.Hour
	// Old counts beat none while GitHub is away, but not for ever.
	pullsTrust = 24 * time.Hour
	pullsRetry = 5 * time.Minute
	pullsLimit = 256
)

// ReadPulls asks GitHub for one repository's counts and which repository answered.
type ReadPulls func(ctx context.Context, repository string, now time.Time) (id int64, pulls Pulls, err error)

type pullsAnswer struct {
	id      int64
	pulls   Pulls
	counted time.Time
	next    time.Time
	asking  bool
}

// NewPullCounts keeps each repository's counts in memory and asks again in the
// background about once an hour, only while someone opens the page.
func NewPullCounts(read ReadPulls) PullCounts {
	return NewPullCountsAt(read, time.Now)
}

// NewPullCountsAt is NewPullCounts with its own clock.
func NewPullCountsAt(read ReadPulls, now func() time.Time) PullCounts {
	var mu sync.Mutex
	answers := map[string]*pullsAnswer{}
	ask := func(answer *pullsAnswer, repository string) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		id, pulls, err := read(ctx, repository, now())
		mu.Lock()
		defer mu.Unlock()
		answer.asking = false
		if err != nil {
			answer.next = now().Add(pullsRetry)
			return
		}
		answer.id, answer.pulls, answer.counted, answer.next = id, pulls, now(), now().Add(pullsFresh)
		answer.pulls.CountedAt = answer.counted.UTC().Format(time.RFC3339)
	}
	return func(repository string, id int64) *Pulls {
		if repository == "" {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		answer := answers[repository]
		if answer == nil {
			if len(answers) >= pullsLimit {
				clear(answers)
			}
			answer = &pullsAnswer{}
			answers[repository] = answer
		}
		if !answer.asking && !now().Before(answer.next) {
			answer.asking = true
			go ask(answer, repository)
		}
		if answer.counted.IsZero() || answer.id != id || now().Sub(answer.counted) >= pullsTrust {
			return nil
		}
		pulls := answer.pulls
		return &pulls
	}
}
