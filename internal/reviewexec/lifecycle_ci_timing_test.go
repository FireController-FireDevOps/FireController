package reviewexec

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestRequiredCITimingUsesSelectedRequiredJobs(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	build := reviewprovider.RequiredCheck{Context: "build", AppID: 13}
	validate := reviewprovider.RequiredCheck{Context: "validate", AppID: 13}
	o := reviewprovider.CIObservation{
		State:      "pending",
		ObservedAt: now,
		Target:     reviewprovider.CITarget{RepositoryID: 91, BaseRef: "develop"},
		Authority:  reviewprovider.RequiredCheckAuthority{State: "complete", Branch: "main", Checks: []reviewprovider.RequiredCheck{build, validate}},
		Results:    &reviewprovider.CIResultInventory{},
		Assessment: reviewprovider.RequiredCIAssessment{Checks: []reviewprovider.RequiredCIAssessmentCheck{
			{Context: "build", AppID: 13, State: "satisfied", CheckRunID: 12, RunID: 21, RunAttempt: 2},
			{Context: "validate", AppID: 13, State: "pending", CheckRunID: 14, RunID: 21, RunAttempt: 2},
		}},
		Attempts: []reviewprovider.ActionsAttempt{
			{RunID: 21, RunAttempt: 1, Jobs: []reviewprovider.ActionsJob{
				{CheckRunID: 10, Name: "build", Status: "completed", Conclusion: "success", StartedAt: now.Add(-time.Hour), CompletedAt: now.Add(-45 * time.Minute)},
			}},
			{RunID: 21, RunAttempt: 2, Jobs: []reviewprovider.ActionsJob{
				{CheckRunID: 11, Name: "optional job", Status: "completed", Conclusion: "success", StartedAt: now.Add(-40 * time.Minute), CompletedAt: now},
				{CheckRunID: 12, Name: "build", Status: "completed", Conclusion: "success", StartedAt: now.Add(-20 * time.Minute), CompletedAt: now.Add(-10 * time.Minute)},
				{CheckRunID: 14, Name: "validate", Status: "queued", StartedAt: now.Add(-35 * time.Minute)},
			}},
		},
	}
	if got := requiredCITiming("project", o); !got.StartedAt.Equal(now.Add(-20*time.Minute)) || got.CanQueue || !got.FinishedAt.IsZero() {
		t.Fatalf("pending window = %+v", got)
	}
	o.Assessment.Checks[1].StatusID = 123
	if got := requiredCITiming("project", o); !got.StartedAt.IsZero() || got.CanQueue {
		t.Fatalf("legacy status did not hold the unproven first start: %+v", got)
	}
	o.Assessment.Checks[1].StatusID = 0
	o.State = "satisfied"
	o.Assessment.Checks[1].State = "satisfied"
	job := &o.Attempts[1].Jobs[2]
	job.Status, job.Conclusion, job.StartedAt, job.CompletedAt = "completed", "success", now.Add(-9*time.Minute), now.Add(-time.Minute)
	window := requiredCITiming("project", o)
	if !window.StartedAt.Equal(now.Add(-20*time.Minute)) || !window.FinishedAt.Equal(now.Add(-time.Minute)) ||
		window.Key.BaseRef != "develop" || window.Key.Gate != "main" {
		t.Fatalf("successful window = %+v", window)
	}
	o.Authority.Checks = []reviewprovider.RequiredCheck{validate, build}
	if got := requiredCITiming("project", o); got.Key != window.Key {
		t.Fatal("required-set ordering changed the history key")
	}
	o.Assessment.Checks[1].RunAttempt = 3
	if got := requiredCITiming("project", o); !got.StartedAt.IsZero() || !got.FinishedAt.IsZero() {
		t.Fatalf("superseded job contributed timing: %+v", got)
	}
	o.State, o.Assessment.Checks[1].State = "pending", "pending"
	o.Assessment.Checks[1].RunAttempt = 2
	o.Attempts[1].Jobs = o.Attempts[1].Jobs[2:]
	o.Assessment.Checks = o.Assessment.Checks[1:]
	o.Authority.Checks = []reviewprovider.RequiredCheck{validate}
	o.Attempts[1].Jobs[0].Status = "queued"
	if got := requiredCITiming("project", o); !got.CanQueue || !got.StartedAt.IsZero() {
		t.Fatalf("queued job's placeholder time treated as execution: %+v", got)
	}
	o.State, o.Reason = "unproven", "ci_required_checks_unproven"
	o.Assessment.Checks[0] = reviewprovider.RequiredCIAssessmentCheck{
		Context: "validate", AppID: 13, State: "unproven", Reason: "ci_required_check_missing",
	}
	o.Attempts = nil
	o.Actions = &reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{{Event: "pull_request", Status: "in_progress"}}}
	if got := requiredCITiming("project", o); !got.CanQueue || !got.StartedAt.IsZero() {
		t.Fatalf("active workflow without a required job was not eligible for the queue clock: %+v", got)
	}
	o.Actions.Runs[0].Status = "completed"
	if got := requiredCITiming("project", o); got.CanQueue || !got.StartedAt.IsZero() {
		t.Fatalf("missing CI with no active workflow claimed timing: %+v", got)
	}
}

func TestCITimingUsesRecentDistinctMatchingSamplesAcrossRestart(t *testing.T) {
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	options := LifecycleSyncOptions{Now: func() time.Time { return now }}
	s := newLifecycleSchedule(options)
	head := strings.Repeat("a", 40)
	push := ciPushKey{91, "pr/topic", head}
	s.rememberCIPush(push, now.Add(-time.Minute))
	s.rememberCIPush(push, now.Add(-3*time.Minute))
	s.rememberCIPush(push, now)
	key := ciTimingKey{Project: "project", Repository: 91, Gate: "main", BaseRef: "develop"}
	window := ciTimingWindow{Key: key, Push: push, StartedAt: now.Add(-12 * time.Minute)}
	record := func(key ciTimingKey, char string, age, duration time.Duration) {
		s.rememberCITiming(ciTimingSample{key, strings.Repeat(char, 40), now.Add(-age - duration), now.Add(-age)})
	}
	record(key, "b", 20*time.Minute, 10*time.Minute)
	record(key, "c", 30*time.Minute, 20*time.Minute)
	record(key, "c", 30*time.Minute, 20*time.Minute)
	for _, mismatch := range []ciTimingKey{
		{Project: "other", Repository: 91, Gate: "main", BaseRef: "develop"},
		{Project: "project", Repository: 92, Gate: "main", BaseRef: "develop"},
		{Project: "project", Repository: 91, Gate: "develop", BaseRef: "develop"},
		{Project: "project", Repository: 91, Gate: "main", BaseRef: "stack/parent"},
		{Project: "project", Repository: 91, Gate: "main"},
		{Project: "project", Repository: 91, Gate: "main", BaseRef: "develop", RequiredSet: [32]byte{1}},
	} {
		record(mismatch, "d", 15*time.Minute, 4*time.Minute)
	}
	record(key, "e", ciTimingSampleAge+time.Minute, time.Minute)
	record(key, "a", 11*time.Minute, 2*time.Minute)
	if got := s.ciTimingForDisplay(window, head, now); got == nil || got.TypicalSeconds != 0 {
		t.Fatalf("forecast without three eligible distinct heads: %+v", got)
	}
	record(key, "f", time.Hour, 50*time.Minute)
	path := filepath.Join(t.TempDir(), "lifecycle.gob")
	if err := s.save(path); err != nil {
		t.Fatal(err)
	}
	restarted := newLifecycleSchedule(options)
	restarted.restore(path)
	if got := restarted.ciTimingForDisplay(window, head, now); got == nil ||
		got.StartedAt != observationTime(window.StartedAt) || got.TypicalSeconds != 1200 {
		t.Fatalf("restored median = %+v", got)
	}
	queued := ciTimingWindow{Key: key, Push: push, CanQueue: true}
	if got := restarted.ciTimingForDisplay(queued, head, now); got == nil ||
		got.QueuedAt != observationTime(now.Add(-3*time.Minute)) || got.TypicalSeconds != 0 {
		t.Fatalf("restored queue clock = %+v", got)
	}
	queued.Push.Branch = "different"
	if got := restarted.ciTimingForDisplay(queued, head, now); got != nil {
		t.Fatalf("another branch provided a queue clock: %+v", got)
	}
}
