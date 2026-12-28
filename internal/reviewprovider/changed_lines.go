package reviewprovider

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	// GitHub lists at most this many files in one comparison, so a full list
	// may be cut short and its line count can't be trusted.
	githubCompareFilesLimit = 300
	// One comparison is asked for at most once in this time, whatever goes
	// wrong: refused, too slow or still running for another page read.
	changedLinesRetry = 10 * time.Minute
)

type changedLinesMemo struct {
	mu    sync.Mutex
	lines map[string]int64
	asked map[string]time.Time
}

var changedLines = &changedLinesMemo{lines: map[string]int64{}, asked: map[string]time.Time{}}

type githubCompareFiles struct {
	Files []struct {
		Additions int64 `json:"additions,required"`
		Deletions int64 `json:"deletions,required"`
	} `json:"files"`
}

// ChangedLines counts the lines added and removed between two exact commits.
// The answer never changes, so it is remembered for the process.
func (g *GitHub) ChangedLines(ctx context.Context, repository, from, to string) (int64, error) {
	if !validRepositorySelector(repository) || !validSHA(from) || !validSHA(to) {
		return 0, invalidSelector()
	}
	if from == to {
		return 0, nil
	}
	key := repository + "\x00" + from + "\x00" + to
	changedLines.mu.Lock()
	known, ok := changedLines.lines[key]
	asked, waiting := changedLines.asked[key]
	waiting = waiting && time.Since(asked) < changedLinesRetry
	if !ok && !waiting {
		if len(changedLines.lines)+len(changedLines.asked) >= 4096 {
			clear(changedLines.lines)
			clear(changedLines.asked)
		}
		changedLines.asked[key] = time.Now()
	}
	changedLines.mu.Unlock()
	if ok {
		return known, nil
	}
	if waiting {
		return 0, providerError("provider_unavailable", "GitHub has not compared these commits yet.", 0, 0, false)
	}
	var raw githubCompareFiles
	err := g.getJSON(ctx, "/repos/"+repository+"/compare/"+from+"..."+to, url.Values{"per_page": {"1"}}, &raw)
	if err == nil && (raw.Files == nil || len(raw.Files) >= githubCompareFilesLimit) {
		err = invalidResponse(false, http.StatusOK)
	}
	if err != nil {
		return 0, err
	}
	var total int64
	for _, file := range raw.Files {
		for _, count := range []int64{file.Additions, file.Deletions} {
			if count < 0 || count > math.MaxInt64-total {
				return 0, invalidResponse(false, http.StatusOK)
			}
			total += count
		}
	}
	changedLines.mu.Lock()
	defer changedLines.mu.Unlock()
	delete(changedLines.asked, key)
	changedLines.lines[key] = total
	return total, nil
}
