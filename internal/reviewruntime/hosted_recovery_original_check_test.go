package reviewruntime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type hostedOriginalCheckFixture struct {
	HostedRecoveryReader
	comments func(string, int64) ([]reviewprovider.IssueComment, error)
	observe  func(string, string, reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error)
}

func (f hostedOriginalCheckFixture) ObserveHostedActivity(_ context.Context, repo, head string, sel reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error) {
	return f.observe(repo, head, sel)
}

func (f hostedOriginalCheckFixture) IssueComments(_ context.Context, repo string, pull int64) ([]reviewprovider.IssueComment, error) {
	return f.comments(repo, pull)
}

func TestHostedOriginalCheckIsBoundAndDiagnosticOnly(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	anchor := reviewexec.Anchor{CandidateSHA: "original"}
	trigger := reviewprovider.HostedTriggerRecovery{State: "adopted", CommentID: 12, CreatedAt: at}
	driver := &HostedDriver{capability: OperatorCapability{Hosted: &HostedSettings{
		ProgressMode: "check_run", ProgressAppID: 17, ProviderActorID: 101,
	}}}
	selector := driver.hostedOriginalCheckSelector()
	selector.CheckID = 10
	for _, tc := range []struct {
		name     string
		activity reviewprovider.HostedActivity
		fail     bool
		want     int64
	}{
		{"matched", reviewprovider.HostedActivity{SourceID: 10, State: "active", StartedAt: at, ObservedAt: at.Add(time.Minute)}, false, 10},
		{"completed", reviewprovider.HostedActivity{SourceID: 10, State: "idle", StartedAt: at, CompletedAt: at.Add(time.Second), ObservedAt: at.Add(time.Minute)}, false, 10},
		{"replacement", reviewprovider.HostedActivity{SourceID: 11, State: "active", StartedAt: at, ObservedAt: at.Add(time.Minute)}, false, 0},
		{"older", reviewprovider.HostedActivity{SourceID: 10, State: "active", StartedAt: at.Add(-time.Second), ObservedAt: at.Add(time.Minute)}, false, 0},
		{"unknown", reviewprovider.HostedActivity{SourceID: 10, State: "unproven", StartedAt: at, ObservedAt: at.Add(time.Minute)}, false, 0},
		{"unproved finish", reviewprovider.HostedActivity{SourceID: 10, State: "idle", StartedAt: at, ObservedAt: at.Add(time.Minute)}, false, 0},
		{"provider error", reviewprovider.HostedActivity{SourceID: 10, State: "active", StartedAt: at, ObservedAt: at.Add(time.Minute)}, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := hostedOriginalCheckFixture{observe: func(repo, head string, s reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error) {
				if repo != "owner/repo" || head != anchor.CandidateSHA || s.TriggerAt != at || s.Mode != "check_run" || s.AppID != 17 || s.ProviderActorID != 101 || s.CheckID != 10 {
					t.Fatalf("lost original binding: %q %q %+v", repo, head, s)
				}
				if tc.fail {
					return tc.activity, errors.New("fixture failure")
				}
				return tc.activity, nil
			}}
			got, retryAfter, failure := hostedOriginalCheck(t.Context(), f, "owner/repo", anchor, trigger, selector)
			if got.SourceID != tc.want || retryAfter != 0 {
				t.Fatalf("got %+v retry=%d; want source %d with no retry", got, retryAfter, tc.want)
			}
			if tc.fail {
				var safe *reviewprovider.Error
				if !errors.As(failure, &safe) || safe == nil || safe.Code != "provider_unavailable" ||
					safe.RetryAfterSeconds != 0 || strings.Contains(failure.Error(), "fixture failure") {
					t.Fatalf("wanted sanitized observer-only provider failure, got %v", failure)
				}
			} else if failure != nil {
				t.Fatalf("unexpected observer failure: %v", failure)
			}
		})
	}
}

func TestHostedOriginalCheckLaterCommandsBoundAttribution(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	trigger := reviewprovider.HostedTriggerRecovery{CommentID: 12, CreatedAt: at}
	for _, command := range []string{"review", "full review", "resume"} {
		t.Run(command, func(t *testing.T) {
			comments := []reviewprovider.IssueComment{
				{ID: 12, CreatedAt: at, Body: "@coderabbitai full review"},
				{ID: 13, CreatedAt: at.Add(time.Second), Body: "> @coderabbitai review"},
				{ID: 14, CreatedAt: at.Add(time.Second), Body: "~~~\n@coderabbitai review\n~~~"},
				{ID: 15, CreatedAt: at.Add(time.Second), Body: "    @coderabbitai review"},
				{ID: 16, CreatedAt: at.Add(time.Second), Body: "<pre>\n@coderabbitai review\n</pre>"},
				{ID: 17, CreatedAt: at.Add(time.Second), Body: "<blockquote>\n@coderabbitai review\n</blockquote>"},
				{ID: 18, CreatedAt: at.Add(3 * time.Second), Body: "Please check this.\n@coderabbitai " + command + " now"},
			}
			if got := hostedOriginalCheckBefore(comments, trigger); !got.Equal(at.Add(3 * time.Second)) {
				t.Fatal(got)
			}
			comments = append(comments, reviewprovider.IssueComment{ID: 19, CreatedAt: at, Body: "@CodeRabbitAI full review"})
			if got := hostedOriginalCheckBefore(comments, trigger); !got.Equal(at) {
				t.Fatal(got)
			}
		})
	}
}

func TestHostedOriginalCheckRevalidatesUnboundCommandWindow(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	anchor := reviewexec.Anchor{CandidateSHA: "original", PullNumber: 42}
	trigger := reviewprovider.HostedTriggerRecovery{State: "adopted", CommentID: 12, CreatedAt: at}
	accepted := reviewprovider.IssueComment{ID: 12, CreatedAt: at, Body: "@coderabbitai full review"}
	limited := &reviewprovider.Error{Code: "provider_rate_limited", RetryAfterSeconds: 3600}
	for _, tc := range []struct {
		name          string
		comments      []reviewprovider.IssueComment
		activityErr   error
		commentsErr   error
		source, retry int64
	}{
		{"valid original", []reviewprovider.IssueComment{accepted}, nil, nil, 10, 0},
		{"late competing command", []reviewprovider.IssueComment{accepted, {ID: 13, CreatedAt: at.Add(time.Second), Body: "@coderabbitai review"}}, nil, nil, 0, 0},
		{"late competing command beside comment", []reviewprovider.IssueComment{accepted, {ID: 13, CreatedAt: at.Add(time.Second), Body: "@coderabbitai review <!-- note -->"}}, nil, nil, 0, 0},
		{"same start competing command", []reviewprovider.IssueComment{accepted, {ID: 14, CreatedAt: at.Add(2 * time.Second), Body: "@coderabbitai full review"}}, nil, nil, 0, 0},
		{"command after start", []reviewprovider.IssueComment{accepted, {ID: 15, CreatedAt: at.Add(3 * time.Second), Body: "@coderabbitai full review"}}, nil, nil, 10, 0},
		{"edited competitor now benign", []reviewprovider.IssueComment{accepted, {ID: 16, CreatedAt: at.Add(time.Second), UpdatedAt: at.Add(2 * time.Second), Body: "edited"}}, nil, nil, 0, 0},
		{"older comment edited into attribution window", []reviewprovider.IssueComment{accepted, {ID: 17, CreatedAt: at.Add(-time.Second), UpdatedAt: at.Add(time.Second), Body: "edited"}}, nil, nil, 0, 0},
		{"edit after start can erase earlier competing command", []reviewprovider.IssueComment{accepted, {ID: 18, CreatedAt: at.Add(time.Second), UpdatedAt: at.Add(3 * time.Second), Body: "edited"}}, nil, nil, 0, 0},
		{"only edited before window", []reviewprovider.IssueComment{accepted, {ID: 19, CreatedAt: at.Add(-2 * time.Second), UpdatedAt: at.Add(-time.Second), Body: "edited"}}, nil, nil, 10, 0},
		{"edit on comment posted after check started", []reviewprovider.IssueComment{accepted, {ID: 20, CreatedAt: at.Add(3 * time.Second), UpdatedAt: at.Add(4 * time.Second), Body: "edited"}}, nil, nil, 10, 0},
		{"missing original", nil, nil, nil, 0, 0},
		{"rate-limited history", nil, nil, limited, 0, 3600},
		{"rate-limited activity", nil, limited, nil, 0, 3600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readActivity := false
			fixture := hostedOriginalCheckFixture{
				observe: func(repo, head string, s reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error) {
					readActivity = true
					return reviewprovider.HostedActivity{SourceID: 10, State: "active", StartedAt: at.Add(2 * time.Second), ObservedAt: at.Add(10 * time.Second)}, tc.activityErr
				},
				comments: func(repo string, pull int64) ([]reviewprovider.IssueComment, error) {
					if !readActivity || tc.activityErr != nil || repo != "owner/repo" || pull != 42 {
						t.Fatal("fresh history must follow successful activity and use the same subject")
					}
					return tc.comments, tc.commentsErr
				},
			}
			got, retryAfter, failure := hostedOriginalCheck(t.Context(), fixture, "owner/repo", anchor, trigger, reviewprovider.HostedActivitySelector{Mode: "check_run"})
			reported := (RecoveredHosted{optionalObserverFailure: failure}).observerFailure("publication_not_proven", nil)
			if tc.retry == 0 && reported != nil {
				t.Fatalf("successful optional read retained an observer failure: %v", reported)
			}
			if tc.retry != 0 {
				safe, ok := reported.(*reviewprovider.Error)
				if !ok || safe == limited || safe.Code != "provider_rate_limited" || safe.RetryAfterSeconds != 0 {
					t.Fatalf("observer did not receive only the safe failure category: %v", reported)
				}
			}
			if got.SourceID != tc.source || retryAfter != tc.retry {
				t.Fatalf("got source=%d retry=%d, want %d/%d", got.SourceID, retryAfter, tc.source, tc.retry)
			}
		})
	}
}
