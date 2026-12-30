package client

import (
	"reflect"
	"strings"
	"testing"
)

func TestRetainedSourceRetryPreservesCurrentProjectPauseDisplay(t *testing.T) {
	retry := &ReviewSourceRetry{
		AttemptID: "synthetic-attempt", ObservedAt: "2026-11-01T00:00:00Z",
		RetryNotBefore: "2026-11-01T00:01:00Z", Sequence: 1,
	}
	for _, channel := range []string{"cli", "hosted"} {
		for _, tc := range []struct {
			name, cause, explanation string
			wait                     *ReviewOperationWait
			projectPause             bool
			retainedDeadline         bool
		}{
			{"current project pause", "project_paused", "Project execution is paused.", &ReviewOperationWait{SourceRetry: retry}, true, true},
			{"project pause without retry", "project_paused", "Project execution is paused.", nil, true, false},
			{"explicit operation pause", "project_paused", "paused before review dispatch", &ReviewOperationWait{SourceRetry: retry, Paused: true}, false, false},
			{"ordinary source retry", "", "bounded automatic retry", &ReviewOperationWait{SourceRetry: retry}, false, false},
		} {
			t.Run(channel+"/"+tc.name, func(t *testing.T) {
				full := ReviewOperation{Channel: channel, State: "queued", Wait: tc.wait, queuedCause: tc.cause}
				compact := ReviewOperationStatus{Channel: channel, State: "queued", NextAction: "wait", Wait: tc.wait, queuedCause: tc.cause}
				fullOut := AgentReviewOperation(full)
				compactOut := AgentReviewOperationStatus(compact)
				if !reflect.DeepEqual(fullOut.ReviewOperation, full) || !reflect.DeepEqual(compactOut.ReviewOperationStatus, compact) {
					t.Fatal("display-only projection changed original facts")
				}
				for _, guidance := range []*ReviewOperationDiagnostic{fullOut.Diagnostic, compactOut.Diagnostic} {
					if guidance == nil || !strings.Contains(guidance.Explanation, tc.explanation) {
						t.Fatalf("current wait explanation missing: %+v", guidance)
					}
					if tc.projectPause && guidance.NextAction != queuedOperationDiagnostic("project_paused").NextAction {
						t.Fatal("current project pause action text changed")
					}
					if tc.retainedDeadline && (!strings.Contains(guidance.Explanation, "source-retry deadline is retained") || !strings.Contains(guidance.Explanation, "not a promised start")) {
						t.Fatal("retained deadline display missing")
					}
				}
			})
		}
	}
}

func TestRetainedSourceRetryKeepsCurrentQueueDiagnostic(t *testing.T) {
	const retained = " The recorded source-retry deadline is retained; it is not a promised start time."
	wait := &ReviewOperationWait{SourceRetry: &ReviewSourceRetry{}}
	for _, tc := range []struct{ cause, channel string }{
		{"project_paused", "hosted"},
		{"automation_authorization_changed", "hosted"},
		{"reservation_busy", "hosted"},
		{"queue_order", "hosted"},
		{"queue_order_check", "hosted"},
		{"hosted_prior_cooldown", "hosted"},
		{"cli_draft_wait", "cli"},
		{"cli_quota_wait", "cli"},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			want := queuedOperationDiagnostic(tc.cause)
			want.Explanation += retained
			got := AgentReviewOperation(ReviewOperation{Wait: wait, Channel: tc.channel, State: "queued", Reason: "", queuedCause: tc.cause}).Diagnostic
			if !reflect.DeepEqual(got, want) {
				t.Errorf("existing queue diagnostic not retained for %s", tc.cause)
			}
		})
	}
	for _, tc := range []struct{ cause, channel string }{
		{"", "hosted"}, {"unknown_current_cause", "hosted"}, {"cooldown", "hosted"},
		{"awaiting_scheduler", "hosted"}, {"cli_quota_wait", "hosted"},
	} {
		want := operationWaitDiagnostic(wait, tc.channel, "source_rate_limit_wait")
		got := AgentReviewOperation(ReviewOperation{Wait: wait, Channel: tc.channel, State: "queued", Reason: "source_rate_limit_wait", queuedCause: tc.cause}).Diagnostic
		if !reflect.DeepEqual(got, want) {
			t.Errorf("retained retry display changed for %q", tc.cause)
		}
	}
	paused := &ReviewOperationWait{SourceRetry: &ReviewSourceRetry{}, Paused: true}
	want := operationWaitDiagnostic(paused, "hosted", "")
	got := AgentReviewOperation(ReviewOperation{Wait: paused, Channel: "hosted", State: "queued", Reason: "", queuedCause: "queue_order"}).Diagnostic
	if !reflect.DeepEqual(got, want) {
		t.Error("explicit operation pause lost precedence")
	}
}
