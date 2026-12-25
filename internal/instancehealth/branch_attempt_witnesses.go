package instancehealth

import (
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const (
	branchWitnessTTL     = time.Hour
	maxBranchWitnesses   = 2048
	maxBranchWitnessJobs = 20000
)

type branchSourceAuthorityReader interface {
	BranchSourceAuthority() (string, int64)
}

type branchAttemptWitnessKey struct {
	subject, repository, capability string
	revision                        int64
	run                             reviewprovider.ActionsHeadRun
}

type branchAttemptWitness struct {
	recorded time.Time
	checks   []reviewprovider.CICheckRun
}

// Guarded by Monitor.mu. This is process-local acquisition progress, not
// retained issue state, a provider liveness claim, or a cached branch verdict.
type branchAttemptWitnessCache struct {
	values map[branchAttemptWitnessKey]branchAttemptWitness
	jobs   int
}

func (m *Monitor) branchAttemptWitnesses(reader BranchCIReader, subject, repo string) (func(reviewprovider.ActionsHeadRun) ([]reviewprovider.CICheckRun, bool), func(reviewprovider.ActionsHeadRun, []reviewprovider.CICheckRun)) {
	source, ok := reader.(branchSourceAuthorityReader)
	if !ok {
		return nil, nil
	}
	capability, revision := source.BranchSourceAuthority()
	if capability == "" || revision <= 0 {
		return nil, nil
	}
	key := func(run reviewprovider.ActionsHeadRun) branchAttemptWitnessKey {
		run.Repository = strings.ToLower(run.Repository)
		run.UpdatedAt = run.UpdatedAt.UTC()
		run.CreatedAt = run.CreatedAt.UTC()
		return branchAttemptWitnessKey{subject, strings.ToLower(repo), capability, revision, run}
	}
	return func(run reviewprovider.ActionsHeadRun) ([]reviewprovider.CICheckRun, bool) {
			m.mu.Lock()
			defer m.mu.Unlock()
			k := key(run)
			now := time.Now()
			entry, found := m.branchWitnesses.values[k]
			if !found || now.Sub(entry.recorded) >= branchWitnessTTL {
				return nil, false
			}
			// Acquisition makes progress across polls only while the fresh
			// inventory supplies the exact same full witness key.
			entry.recorded = now
			m.branchWitnesses.values[k] = entry
			return entry.checks, true
		}, func(run reviewprovider.ActionsHeadRun, checks []reviewprovider.CICheckRun) {
			if len(checks) > maxBranchWitnessJobs {
				return
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			cache := &m.branchWitnesses
			if cache.values == nil {
				cache.values = make(map[branchAttemptWitnessKey]branchAttemptWitness)
			}
			now := time.Now()
			k := key(run)
			cache.drop(k)
			for len(cache.values) >= maxBranchWitnesses || cache.jobs+len(checks) > maxBranchWitnessJobs {
				var oldest branchAttemptWitnessKey
				var stamp time.Time
				for candidate, v := range cache.values {
					if stamp.IsZero() || v.recorded.Before(stamp) {
						oldest, stamp = candidate, v.recorded
					}
				}
				cache.drop(oldest)
			}
			cache.values[k] = branchAttemptWitness{now, checks}
			cache.jobs += len(checks)
		}
}

func (c *branchAttemptWitnessCache) drop(k branchAttemptWitnessKey) {
	c.jobs -= len(c.values[k].checks)
	delete(c.values, k)
}
