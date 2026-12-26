package reviewexec

import (
	"cmp"
	"crypto/sha256"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const (
	ciPushCapacity      = 4096
	ciPushMaxAge        = 24 * time.Hour
	ciTimingCapacity    = 1024
	ciTimingSampleAge   = 14 * 24 * time.Hour
	ciTimingMinSamples  = 3
	ciTimingSampleLimit = 9
)

type ciPushKey struct {
	Repository   int64
	Branch, Head string
}

type ciTimingKey struct {
	Project     string
	Repository  int64
	Gate        string
	BaseRef     string
	RequiredSet [sha256.Size]byte
}

type ciTimingWindow struct {
	Key                   ciTimingKey
	Push                  ciPushKey
	StartedAt, FinishedAt time.Time
	CanQueue              bool
	Fingerprint           string
}

type ciTimingSample struct {
	Key                   ciTimingKey
	Head                  string
	StartedAt, FinishedAt time.Time
}

// requiredCITiming uses only the current attempt jobs selected by the
// required-check assessment. A checked commit status alone has no job clock.
func requiredCITiming(project string, o reviewprovider.CIObservation) ciTimingWindow {
	waiting := CIWaitingForRequiredWorkflow(o)
	if o.Authority.State != "complete" || len(o.Authority.Checks) == 0 ||
		len(o.Assessment.Checks) != len(o.Authority.Checks) || o.Results == nil ||
		(o.State != "satisfied" && o.State != "pending" && !waiting) {
		return ciTimingWindow{}
	}
	type jobKey struct{ check, run, attempt int64 }
	jobs := make(map[jobKey]reviewprovider.ActionsJob)
	for _, attempt := range o.Attempts {
		for _, job := range attempt.Jobs {
			jobs[jobKey{job.CheckRunID, attempt.RunID, attempt.RunAttempt}] = job
		}
	}
	var started, finished time.Time
	success := o.State == "satisfied"
	for _, required := range o.Assessment.Checks {
		if required.CheckRunID == 0 && required.StatusID == 0 && required.Reason == "ci_required_check_missing" && waiting {
			continue
		}
		job, found := jobs[jobKey{required.CheckRunID, required.RunID, required.RunAttempt}]
		if !found || required.State == "unproven" || required.StatusID != 0 {
			return ciTimingWindow{}
		}
		switch job.Status {
		case "queued", "waiting", "pending", "requested":
			continue
		case "completed":
			if job.Conclusion == "skipped" {
				success = false
				continue
			}
			if job.CompletedAt.IsZero() || job.CompletedAt.Before(job.StartedAt) || job.CompletedAt.After(o.ObservedAt) {
				return ciTimingWindow{}
			}
			finished = maxObservationTime(finished, job.CompletedAt)
			success = success && job.Conclusion == "success"
		case "in_progress":
		default:
			return ciTimingWindow{}
		}
		if job.StartedAt.IsZero() || job.StartedAt.After(o.ObservedAt) {
			return ciTimingWindow{}
		}
		if started.IsZero() || job.StartedAt.Before(started) {
			started = job.StartedAt
		}
	}
	if !success || !finished.After(started) || finished.Sub(started) > ciTimingSampleAge {
		finished = time.Time{}
	}
	checks := slices.Clone(o.Authority.Checks)
	slices.SortFunc(checks, func(a, b reviewprovider.RequiredCheck) int {
		if byContext := strings.Compare(a.Context, b.Context); byContext != 0 {
			return byContext
		}
		return cmp.Compare(a.AppID, b.AppID)
	})
	k := ciTimingKey{
		Project: project, Repository: o.Target.RepositoryID, Gate: o.Authority.Branch,
		BaseRef: o.Target.BaseRef, RequiredSet: sha256.Sum256([]byte(encoded(checks))),
	}
	return ciTimingWindow{Key: k, StartedAt: started, FinishedAt: finished, CanQueue: !success && started.IsZero()}
}

// These cache helpers use the lifecycle schedule lock.
func (s *lifecycleSchedule) rememberCIPush(key ciPushKey, at time.Time) {
	if key.Repository <= 0 || key.Branch == "" || !sha.MatchString(key.Head) {
		return
	}
	if s.ciPushes == nil {
		s.ciPushes = make(map[ciPushKey]time.Time)
	}
	if first := s.ciPushes[key]; !first.IsZero() {
		// Two workers can finish admitting pushes in reverse receipt order.
		// Keep the earliest in this window, or start a fresh window after expiry.
		delta := at.Sub(first)
		if delta > ciPushMaxAge || (delta < 0 && delta >= -ciPushMaxAge) {
			s.ciPushes[key] = at
		}
		return
	}
	if len(s.ciPushes) >= ciPushCapacity {
		var oldest ciPushKey
		var oldestAt time.Time
		for k, received := range s.ciPushes {
			if oldestAt.IsZero() || received.Before(oldestAt) {
				oldest, oldestAt = k, received
			}
		}
		delete(s.ciPushes, oldest)
	}
	s.ciPushes[key] = at
}

func (s *lifecycleSchedule) rememberCITiming(sample ciTimingSample) {
	for i, prior := range s.ciTimingSamples {
		if prior.Key == sample.Key && prior.Head == sample.Head {
			if !sample.FinishedAt.After(prior.FinishedAt) {
				return
			}
			s.ciTimingSamples = slices.Delete(s.ciTimingSamples, i, i+1)
			break
		}
	}
	if len(s.ciTimingSamples) == ciTimingCapacity && !sample.FinishedAt.After(s.ciTimingSamples[ciTimingCapacity-1].FinishedAt) {
		return
	}
	index, _ := slices.BinarySearchFunc(s.ciTimingSamples, sample.FinishedAt, func(prior ciTimingSample, finished time.Time) int {
		return finished.Compare(prior.FinishedAt)
	})
	s.ciTimingSamples = slices.Insert(s.ciTimingSamples, index, sample)
	if len(s.ciTimingSamples) > ciTimingCapacity {
		s.ciTimingSamples = slices.Delete(s.ciTimingSamples, ciTimingCapacity, len(s.ciTimingSamples))
	}
}

func (s *lifecycleSchedule) ciTimingForDisplay(window ciTimingWindow, head string, now time.Time) *reviews.CITiming {
	if window.StartedAt.IsZero() {
		if at := s.ciPushes[window.Push]; window.CanQueue && !at.IsZero() && !at.After(now) && now.Sub(at) <= ciPushMaxAge {
			return &reviews.CITiming{QueuedAt: observationTime(at)}
		}
		return nil
	}
	if now.Before(window.StartedAt) {
		return nil
	}
	timing := &reviews.CITiming{StartedAt: observationTime(window.StartedAt)}
	var durations []time.Duration
	for _, sample := range s.ciTimingSamples {
		if now.Sub(sample.FinishedAt) > ciTimingSampleAge {
			break
		}
		if sample.Key != window.Key || sample.Head == head || sample.FinishedAt.After(now) {
			continue
		}
		durations = append(durations, sample.FinishedAt.Sub(sample.StartedAt))
		if len(durations) == ciTimingSampleLimit {
			break
		}
	}
	if len(durations) >= ciTimingMinSamples {
		slices.Sort(durations)
		median := durations[len(durations)/2]
		if len(durations)%2 == 0 {
			median = (durations[len(durations)/2-1] + median) / 2
		}
		timing.TypicalSeconds = int64(median / time.Second)
	}
	return timing
}
