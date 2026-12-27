package reviewprovider

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

// Required-CI reads that fail because of FireController's own reader (a reply
// it refuses) or its access are faults an operator must fix. The required-CI
// and merge-gate observers record their outcomes here. This slice retains
// grouped diagnostics for later instance-health integration; it does not yet
// publish alerts. Normal waits, deadlines and GitHub's own refusals are not recorded.
const (
	// CIReadFaultStreak is how many reads of one PR in a row must fail with
	// the same cause. A single failed read that recovers stays quiet.
	CIReadFaultStreak = 3
	// CIReadFaultLive is how long a failing PR counts without another read.
	// A PR that is closed or no longer read drops out after it.
	CIReadFaultLive = time.Hour
	// ciReadFaultPulls bounds the tracker; preserve a stable live sample so
	// a sweep larger than the bound cannot erase every streak.
	ciReadFaultPulls = 512
)

type ciReadKey struct{ repositoryID, pull int64 }

type ciReadStreak struct {
	cause, repository string
	count             int
	first, last       time.Time
}

type ciReadTracker struct {
	sync.Mutex
	started time.Time
	pulls   map[ciReadKey]ciReadStreak
}

var ciReadFaults = newCIReadTracker(time.Now())

func newCIReadTracker(started time.Time) *ciReadTracker {
	return &ciReadTracker{started: started, pulls: map[ciReadKey]ciReadStreak{}}
}

// CIReadFault is one cause still failing on at least one PR.
type CIReadFault struct {
	Cause        string
	Pulls        int      // tracked failing PRs, not a census when the tracker is full
	Repositories []string // sorted, at most three
	Since        time.Time
}

// ciReadFaultCause names a reader fault with the same words the stored CI
// reason uses, or returns "" for outcomes that are not the reader's fault.
func ciReadFaultCause(stage string, err error) string {
	var failure *Error
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || IsGitHubRequestDeadline(err) ||
		!errors.As(err, &failure) || failure == nil || failure.transport {
		return ""
	}
	switch failure.Code {
	case "provider_invalid_response":
		cause := "ci_provider_invalid_response"
		if stage != "" {
			cause += "_" + stage
		}
		if issue := CIResultIssue(err); issue != "" {
			cause += "_" + issue
		}
		return cause
	case "provider_unauthorized":
		return "ci_provider_unauthorized"
	}
	return ""
}

// ciReadCompletions belongs to one observation or one ordered pair. Shared
// authority, branch and count reads return the same provider error to both
// members. If collection stops, only the first reader owns that response.
// Independent failures have distinct identities even with the same code.
type ciReadCompletions struct {
	first *Error
}

// finish settles a member once, before deferred cancellation or publication.
// A classified response survives cancellation. A nil result after cancellation
// cannot establish recovery, even if the observer returned an explanation.
func (c *ciReadCompletions) finish(ctx context.Context, out *CIObservation, stage string, err error) error {
	out.ObservedAt = time.Now().UTC()
	if err == nil {
		if ctx.Err() == nil {
			ciReadFaults.record(out.Target, stage, nil, out.ObservedAt)
		}
		return nil
	}
	var failure *Error
	if errors.As(err, &failure) && failure != nil && (failure != c.first || ctx.Err() == nil) {
		c.first = failure
		ciReadFaults.record(out.Target, stage, err, out.ObservedAt)
	}
	return &ciCollectionError{stage: stage, cause: err}
}

func (t *ciReadTracker) record(target CITarget, stage string, err error, now time.Time) {
	key := ciReadKey{target.RepositoryID, target.PullNumber}
	t.Lock()
	defer t.Unlock()
	if err == nil {
		delete(t.pulls, key)
		return
	}
	cause := ciReadFaultCause(stage, err)
	if cause == "" {
		return
	}
	streak, found := t.pulls[key]
	if !found || streak.cause != cause || now.Sub(streak.last) >= CIReadFaultLive {
		streak = ciReadStreak{cause: cause, first: now}
	}
	streak.repository, streak.count, streak.last = target.Repository, streak.count+1, now
	if !found && len(t.pulls) >= ciReadFaultPulls && !t.makeRoom(cause, now) {
		return
	}
	t.pulls[key] = streak
}

// makeRoom admits a new sample without rotating live same-cause streaks.
// Expired entries cannot contribute evidence. At capacity, reserve a sample
// for an unseen cause by replacing a redundant sample of a represented cause,
// preferring unconfirmed streaks. When all samples are unique and live, wait
// for recovery or expiration rather than churn through every PR in a sweep.
func (t *ciReadTracker) makeRoom(cause string, now time.Time) bool {
	counts := make(map[string]int)
	var expired ciReadKey
	var expiredAt time.Time
	foundExpired := false
	for k, s := range t.pulls {
		if now.Sub(s.last) >= CIReadFaultLive && (!foundExpired || s.last.Before(expiredAt)) {
			expired, expiredAt, foundExpired = k, s.last, true
		}
		counts[s.cause]++
	}
	if foundExpired {
		delete(t.pulls, expired)
		return true
	}
	if counts[cause] > 0 {
		return false
	}
	var victim ciReadKey
	var candidate ciReadStreak
	found := false
	for k, s := range t.pulls {
		if counts[s.cause] < 2 {
			continue
		}
		if !found || s.count < candidate.count ||
			(s.count == candidate.count && s.last.Before(candidate.last)) {
			victim, candidate, found = k, s, true
		}
	}
	if found {
		delete(t.pulls, victim)
	}
	return found
}

// CIReadFaults lists the causes failing CIReadFaultStreak reads in a row on at
// least one PR within CIReadFaultLive, sorted by cause. settled is false until
// the process has run long enough to have seen a still-broken reader fail
// again, so a restart does not clear an open alert it cannot yet judge.
func CIReadFaults(now time.Time) (faults []CIReadFault, settled bool) {
	return ciReadFaults.faults(now)
}

func (t *ciReadTracker) faults(now time.Time) (faults []CIReadFault, settled bool) {
	t.Lock()
	defer t.Unlock()
	byCause := map[string]*CIReadFault{}
	for key, streak := range t.pulls {
		if now.Sub(streak.last) >= CIReadFaultLive {
			delete(t.pulls, key)
			continue
		}
		if streak.count < CIReadFaultStreak {
			continue
		}
		fault := byCause[streak.cause]
		if fault == nil {
			fault = &CIReadFault{Cause: streak.cause, Since: streak.first}
			byCause[streak.cause] = fault
		}
		fault.Pulls++
		if streak.first.Before(fault.Since) {
			fault.Since = streak.first
		}
		if !slices.ContainsFunc(fault.Repositories, func(r string) bool { return strings.EqualFold(r, streak.repository) }) {
			fault.Repositories = append(fault.Repositories, streak.repository)
		}
	}
	for _, fault := range byCause {
		slices.Sort(fault.Repositories)
		fault.Repositories = fault.Repositories[:min(len(fault.Repositories), 3)]
		faults = append(faults, *fault)
	}
	slices.SortFunc(faults, func(a, b CIReadFault) int { return strings.Compare(a.Cause, b.Cause) })
	return faults, now.Sub(t.started) >= ciReadFaultSettle
}

// ciReadFaultSettle is long enough for the merge gate and source refreshes to
// read a failing PR CIReadFaultStreak times after a restart.
const ciReadFaultSettle = 15 * time.Minute
