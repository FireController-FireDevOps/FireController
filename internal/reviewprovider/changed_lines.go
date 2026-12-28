package reviewprovider

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	// GitHub lists at most this many files in one comparison, so a full list
	// may be cut short and its line count can't be trusted.
	githubCompareFilesLimit = 300
	// One comparison is asked for at most once in this time, whatever goes
	// wrong: refused, too slow or still running for another page read.
	changedLinesRetry    = 10 * time.Minute
	changedLinesCapacity = 4096
)

type changedLinesAttempt struct {
	askedAt  time.Time
	inFlight bool
}

type changedLinesMemo struct {
	mu    sync.Mutex
	lines map[string]int64
	asked map[string]changedLinesAttempt
}

func newChangedLinesMemo() *changedLinesMemo {
	return &changedLinesMemo{lines: map[string]int64{}, asked: map[string]changedLinesAttempt{}}
}

// admit reserves a slot before contacting GitHub. An active request keeps its
// slot even past the retry interval; a failed request retains its original
// attempt time until the cooldown expires.
func (m *changedLinesMemo) admit(key string, clock func() time.Time) (known int64, cached, admitted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Adapters constructed directly and by NewGitHub use the same zero-value
	// memo; initialize its maps only on the first admission.
	if m.lines == nil {
		m.lines = make(map[string]int64)
	}
	if m.asked == nil {
		m.asked = make(map[string]changedLinesAttempt)
	}
	now := clock()
	if known, ok := m.lines[key]; ok {
		return known, true, false
	}
	if attempt, ok := m.asked[key]; ok {
		if attempt.inFlight || now.Sub(attempt.askedAt) < changedLinesRetry {
			return 0, false, false
		}
		delete(m.asked, key)
	}
	if len(m.lines)+len(m.asked) >= changedLinesCapacity {
		for other, attempt := range m.asked {
			if !attempt.inFlight && now.Sub(attempt.askedAt) >= changedLinesRetry {
				delete(m.asked, other)
			}
		}
	}
	if len(m.lines)+len(m.asked) >= changedLinesCapacity {
		// A completed result may be fetched again. Do not sacrifice a
		// live retry marker when no completed slot can be evicted.
		for other := range m.lines {
			delete(m.lines, other)
			break
		}
	}
	if len(m.lines)+len(m.asked) >= changedLinesCapacity {
		return 0, false, false
	}
	m.asked[key] = changedLinesAttempt{askedAt: now, inFlight: true}
	return 0, false, true
}

func (m *changedLinesMemo) finish(key string, total int64, success bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if success {
		// Transfer the reserved slot, rather than increasing the total.
		delete(m.asked, key)
		m.lines[key] = total
		return
	}
	attempt := m.asked[key]
	attempt.inFlight = false
	m.asked[key] = attempt
}

type githubCompareFiles struct {
	MergeBase struct {
		SHA string `json:"sha"`
	} `json:"merge_base_commit"`
	Files []struct {
		Additions int64 `json:"additions,required"`
		Deletions int64 `json:"deletions,required"`
	} `json:"files"`
}

// ChangedLines counts the lines added and removed between two exact commits.
// The answer never changes, so it is remembered in a bounded cache owned by
// this credential-bound adapter. Results and retry markers cannot cross adapters.
func (g *GitHub) ChangedLines(ctx context.Context, repository, from, to string) (int64, error) {
	return g.changedLines.compare(ctx, g, repository, from, to)
}

func (m *changedLinesMemo) compare(ctx context.Context, g *GitHub, repository, from, to string) (int64, error) {
	if !validRepositorySelector(repository) || !validSHA(from) || !validSHA(to) {
		return 0, invalidSelector()
	}
	if from == to {
		return 0, nil
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	key := repository + "\x00" + from + "\x00" + to
	known, cached, admitted := m.admit(key, time.Now)
	if cached {
		return known, nil
	}
	if !admitted {
		return 0, providerError("provider_unavailable", "GitHub has not compared these commits yet.", 0, 0, false)
	}
	var total int64
	success := false
	defer func() { m.finish(key, total, success) }()
	var raw githubCompareFiles
	err := g.getJSON(ctx, "/repos/"+repository+"/compare/"+from+"..."+to, url.Values{"per_page": {"1"}}, &raw)
	// GitHub compares from the merge base. A reversed or diverged
	// comparison cannot establish the requested two-commit total.
	if err == nil && (!strings.EqualFold(raw.MergeBase.SHA, from) || raw.Files == nil || len(raw.Files) >= githubCompareFilesLimit) {
		err = invalidResponse(false, http.StatusOK)
	}
	if err != nil {
		return 0, err
	}
	for _, file := range raw.Files {
		// A zero pair can be a binary change or rename, but GitHub also
		// returns it for files beyond the response's diff budget. There
		// is no completeness flag. Keep only the retry marker in this case.
		if file.Additions == 0 && file.Deletions == 0 {
			return 0, invalidResponse(false, http.StatusOK)
		}
		for _, count := range []int64{file.Additions, file.Deletions} {
			if count < 0 || count > math.MaxInt64-total {
				return 0, invalidResponse(false, http.StatusOK)
			}
			total += count
		}
	}
	success = true
	return total, nil
}
