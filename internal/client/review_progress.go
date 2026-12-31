package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviewsize"
)

const maxReviewProgressResponse = 1 << 20

// NextReviews is the server's stored answer to which PR each review lane takes
// next, or why it takes none. It is the same read the website shows.
type NextReviews struct {
	ProjectID             string              `json:"project_id"`
	Configured            bool                `json:"configured"`
	RepositoryID          int64               `json:"repository_id"`
	ConfigurationRevision int64               `json:"configuration_revision"`
	PolicyRevision        int64               `json:"policy_revision"`
	SnapshotID            string              `json:"snapshot_id,omitempty"`
	Queue                 []int64             `json:"queue"`
	Channels              []NextReviewChannel `json:"channels"`
}

type NextReviewSourceProgress struct {
	VerifiedPullCount        int   `json:"verified_pull_count"`
	QueuePullCount           int   `json:"queue_pull_count"`
	NextUnverifiedPullNumber int64 `json:"next_unverified_pull_number,omitempty"`
}

type NextReviewPull struct {
	PullNumber int64  `json:"pull_number"`
	HeadSHA    string `json:"head_sha"`
	BaseSHA    string `json:"base_sha"`
	BaseRef    string `json:"base_ref"`
}

type NextReviewChannel struct {
	FileLimitHolds   []NextReviewPull          `json:"file_limit_holds,omitempty"`
	QueuedPriority   *NextReviewPull           `json:"queued_priority,omitempty"`
	SourceProgress   *NextReviewSourceProgress `json:"source_progress,omitempty"`
	ReviewSize       *reviewsize.Assessment    `json:"review_size,omitempty"`
	Channel          string                    `json:"channel"`
	State            string                    `json:"state"`
	Reason           string                    `json:"reason,omitempty"`
	PullNumber       int64                     `json:"pull_number,omitempty"`
	HeadSHA          string                    `json:"head_sha,omitempty"`
	BaseSHA          string                    `json:"base_sha,omitempty"`
	BaseRef          string                    `json:"base_ref,omitempty"`
	SourceObservedAt string                    `json:"source_observed_at,omitempty"`
	CheckedAt        string                    `json:"checked_at,omitempty"`
	Selection        string                    `json:"selection,omitempty"`
	AccountWait      string                    `json:"account_wait,omitempty"`
	AccountRetryAt   string                    `json:"account_retry_at,omitempty"`
	BusyPullNumber   int64                     `json:"busy_pull_number,omitempty"`
}

// NextReviews reads which PR is next on each lane. It is provider-free and
// starts nothing.
func (c *Client) NextReviews(ctx context.Context) (NextReviews, error) {
	var out NextReviews
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("reviews", "next"), nil, true, "", nil, http.StatusOK, false, &out, maxReviewListResponse, decodeReviewResponse); err != nil {
		return NextReviews{}, err
	}
	if !validNextReviewDetails(out) || out.ConfigurationRevision < 0 || out.ProjectID != c.identity.ProjectID || out.Configured != (out.ConfigurationRevision > 0) || len(out.Channels) > 2 {
		return NextReviews{}, invalidResponse()
	}
	if len(out.Channels) == 2 && out.Channels[0].Channel == out.Channels[1].Channel {
		return NextReviews{}, invalidResponse()
	}
	for _, v := range out.Channels {
		if !oneReviewOf(v.Channel, "cli", "hosted") || !oneReviewOf(v.State, "ready", "held", "complete", "unknown") ||
			v.State == "ready" && !validPullNumber(v.PullNumber) || v.Selection != "" && v.State != "ready" ||
			v.ReviewSize != nil && !reviewsize.Valid(*v.ReviewSize, v.PullNumber) {
			return NextReviews{}, invalidResponse()
		}
	}
	return out, nil
}

// ReviewProgress is where each selected PR stands on both review lanes: rounds
// used and allowed, what is running, and what a queued review waits for.
type ReviewProgress struct {
	HostedLaneHold      *ReviewHostedLaneHold `json:"hosted_lane_hold,omitempty"`
	HostedCooldownUntil string                `json:"hosted_cooldown_until,omitempty"`
	// HostedCooldownChatLimit says that cooldown is CodeRabbit's chat limit.
	HostedCooldownChatLimit bool                 `json:"hosted_cooldown_chat_limit,omitempty"`
	ProjectID               string               `json:"project_id"`
	EvaluatedAt             string               `json:"evaluated_at"`
	Items                   []ReviewProgressItem `json:"items"`
}

type ReviewHostedLaneHold struct {
	PullNumber int64         `json:"pull_number"`
	Attempt    ReviewAttempt `json:"attempt"`
	// Confirmed says CodeRabbit has started this review, so the next PR no longer waits for it.
	Confirmed bool `json:"confirmed,omitempty"`
}

type ReviewProgressItem struct {
	SubagentPending       int64                   `json:"subagent_pending,omitempty"`
	PullNumber            int64                   `json:"pull_number"`
	Channels              []ReviewProgressChannel `json:"channels"`
	IncomingRoutesPending *int64                  `json:"incoming_routes_pending,omitempty"`
	// Unreadable says a saved review record of this PR cannot be read; it has no channels.
	Unreadable bool `json:"unreadable,omitempty"`
	// FullCIStackWait says reviews closed but the head's full CI waits for this PR's place in its stack.
	FullCIStackWait bool `json:"full_ci_stack_wait,omitempty"`
}

type ReviewProgressChannel struct {
	SubmissionEvidence      *ReviewSubmissionEvidence `json:"submission_evidence,omitempty"`
	ActivityEvidence        *ReviewActivityEvidence   `json:"activity_evidence,omitempty"`
	AbandonedHostedActivity []ReviewActivityEvidence  `json:"abandoned_hosted_activity,omitempty"`
	CancelledWait           *ReviewCancelledWait      `json:"cancelled_wait,omitempty"`
	Wait                    *ReviewOperationWait      `json:"wait,omitempty"`
	WaitChatLimit           bool                      `json:"wait_chat_limit,omitempty"`
	Queue                   *ReviewQueuedPosition     `json:"queue,omitempty"`
	// Place is this lane's place among the PRs waiting for a review, requested
	// or not, and PlaceBehind the PR right before it.
	Place                       int64              `json:"place,omitempty"`
	PlaceBehind                 int64              `json:"place_behind,omitempty"`
	SourceRetry                 *ReviewSourceRetry `json:"source_retry,omitempty"`
	ReplyWait                   *ReviewReplyWait   `json:"reply_wait,omitempty"`
	Channel                     string             `json:"channel"`
	Configured                  bool               `json:"configured"`
	Revision                    int64              `json:"revision"`
	Epoch                       int64              `json:"epoch"`
	Closed                      bool               `json:"closed"`
	Minimum                     int64              `json:"minimum"`
	Maximum                     int64              `json:"maximum"`
	MaximumUnbounded            bool               `json:"maximum_unbounded,omitempty"`
	Taper                       int64              `json:"taper"`
	Used                        int64              `json:"used"`
	Dry                         int64              `json:"dry"`
	Tapered                     bool               `json:"tapered"`
	Pending                     int64              `json:"pending"`
	PendingExecution            *int64             `json:"pending_execution,omitempty"`
	RetainedAdjudicationPending bool               `json:"retained_adjudication_pending,omitempty"`
	FixesPending                bool               `json:"fixes_pending,omitempty"`
	PendingAdjudication         *int64             `json:"pending_adjudication,omitempty"`
	UnreadReviews               bool               `json:"unread_reviews,omitempty"`
	QueuedSince                 string             `json:"queued_since,omitempty"`
	DeploymentDraining          bool               `json:"deployment_draining,omitempty"`
}

type ReviewSubmissionEvidence struct {
	AttemptID   string `json:"attempt_id"`
	HeadSHA     string `json:"head_sha"`
	TriggerID   string `json:"trigger_id"`
	SubmittedAt string `json:"submitted_at"`
}

type ReviewActivityEvidence struct {
	AttemptID            string `json:"attempt_id"`
	HeadSHA              string `json:"head_sha"`
	Kind                 string `json:"kind"`
	ObservedAt           string `json:"observed_at"`
	ProcessStartedAt     string `json:"process_started_at,omitempty"`
	CommentUpdatedAt     string `json:"comment_updated_at,omitempty"`
	SourceCommentID      int64  `json:"source_comment_id,omitempty"`
	ProviderRunID        string `json:"provider_run_id,omitempty"`
	TriggerID            string `json:"trigger_id,omitempty"`
	CheckRunID           int64  `json:"check_run_id,omitempty"`
	CheckStartedAt       string `json:"check_started_at,omitempty"`
	CheckFinishedAt      string `json:"check_finished_at,omitempty"`
	CheckStopped         bool   `json:"check_stopped,omitempty"`
	PublicationRetained  bool   `json:"publication_retained,omitempty"`
	EndedWithoutResultAt string `json:"ended_without_result_at,omitempty"`
}

type ReviewCancelledWait struct {
	BaselineAttemptID string `json:"baseline_attempt_id"`
	HeadSHA           string `json:"head_sha"`
	CancelledAt       string `json:"cancelled_at"`
}

type ReviewQueuedPosition struct {
	Ahead      []int64 `json:"ahead,omitempty"`
	Holding    []int64 `json:"holding,omitempty"`
	More       bool    `json:"more,omitempty"`
	AheadCount *int    `json:"ahead_count,omitempty"`
}

type ReviewReplyWait struct {
	OperationID            string `json:"operation_id"`
	AttemptID              string `json:"attempt_id"`
	State                  string `json:"state"`
	Checks                 int64  `json:"checks"`
	NextCheckAt            string `json:"next_check_at,omitempty"`
	DeadlineAt             string `json:"deadline_at"`
	ReplacementOperationID string `json:"replacement_operation_id,omitempty"`
	Outcome                string `json:"outcome,omitempty"`
}

func ValidateReviewProgressPulls(numbers []int64) error {
	if len(numbers) < 1 || len(numbers) > 100 {
		return validation()
	}
	seen := make(map[int64]bool, len(numbers))
	for _, number := range numbers {
		if !validPullNumber(number) || seen[number] {
			return validation()
		}
		seen[number] = true
	}
	return nil
}

// validReviewProgressAllowance checks only the allowance facts exposed by
// the progress projection. Imported origin and initial streak fields are
// absent here, so do not infer a new streak or apply scheduling policy.
func validReviewProgressAllowance(lane ReviewProgressChannel) bool {
	if !lane.Configured {
		// The absent control projects zero facts. A separately observed wait
		// can still be present and is checked independently.
		return lane.Revision == 0 && lane.Epoch == 0 && !lane.Closed &&
			lane.Minimum == 0 && lane.Maximum == 0 && !lane.MaximumUnbounded &&
			lane.Taper == 0 && lane.Used == 0 && lane.Dry == 0 && !lane.Tapered && lane.Pending == 0
	}
	if lane.Revision < 1 || lane.Epoch < 1 || lane.Epoch > lane.Revision {
		return false
	}
	const safe = 1<<53 - 1 // same retained counter bound as ReviewRoundControl
	if lane.Minimum < 0 || lane.Minimum > safe || lane.Taper < 1 || lane.Taper > 1000 ||
		lane.Used < 0 || lane.Used > safe || lane.Dry < 0 || lane.Dry > safe ||
		lane.Pending < 0 || lane.Pending > safe {
		return false
	}
	if lane.MaximumUnbounded {
		return lane.Maximum == 0
	}
	// A bounded imported allowance may legitimately have a zero maximum.
	return lane.Maximum >= 0 && lane.Maximum <= safe &&
		lane.Minimum <= lane.Maximum && lane.Used <= lane.Maximum
}

// ReviewProgress reads the lanes of 1 to 100 distinct PRs with the same query
// the website sends, so both show the same waits. It is provider-free.
func (c *Client) ReviewProgress(ctx context.Context, numbers []int64) (ReviewProgress, error) {
	if err := ValidateReviewProgressPulls(numbers); err != nil {
		return ReviewProgress{}, err
	}
	selected := make([]string, len(numbers))
	for i, number := range numbers {
		selected[i] = strconv.FormatInt(number, 10)
	}
	query := url.Values{"pull_numbers": {strings.Join(selected, ",")}, "view": {"stages"}}
	for _, name := range []string{"include_activity_evidence", "include_source_retry", "include_reply_wait", "include_queued_since", "include_deployment_draining", "include_hosted_cooldown", "include_chat_limit", "include_unreadable", "include_confirmed_start", "include_queue_place"} {
		query.Set(name, "true")
	}
	var out ReviewProgress
	if err := c.requestBoundedOptions(ctx, http.MethodGet, c.projectPath("reviews", "rounds", "progress"), query, true, "", nil, http.StatusOK, false, &out, maxReviewProgressResponse, decodeReviewResponse, &sourceWaitOptions{reviewProgress: true}); err != nil {
		return ReviewProgress{}, err
	}
	if out.ProjectID != c.identity.ProjectID || len(out.Items) != len(numbers) || !validTimestamp(out.EvaluatedAt) ||
		out.HostedLaneHold != nil && (!validPullNumber(out.HostedLaneHold.PullNumber) || !validReviewAttempt(out.HostedLaneHold.Attempt)) {
		return ReviewProgress{}, invalidResponse()
	}
	for i, item := range out.Items {
		if item.SubagentPending < 0 || item.PullNumber != numbers[i] || item.Unreadable && len(item.Channels) != 0 || !item.Unreadable && len(item.Channels) != 2 {
			return ReviewProgress{}, invalidResponse()
		}
		for j, lane := range item.Channels {
			wait := lane.Wait
			if wait != nil {
				if n := wait.QueueAheadPullNumber; n != 0 && !validPullNumber(n) {
					return ReviewProgress{}, invalidResponse()
				}
				plain := *wait
				plain.QueueAheadPullNumber = 0
				wait = &plain
			}
			if lane.Place < 0 || (lane.Place > 1) != (lane.PlaceBehind != 0) || lane.PlaceBehind != 0 && !validPullNumber(lane.PlaceBehind) {
				return ReviewProgress{}, invalidResponse()
			}
			if lane.Channel != []string{"hosted", "cli"}[j] || !validReviewProgressAllowance(lane) || lane.PendingExecution == nil || lane.PendingAdjudication == nil ||
				*lane.PendingExecution < 0 || *lane.PendingExecution > lane.Pending || *lane.PendingAdjudication != lane.Pending-*lane.PendingExecution || !validReviewOperationWait(wait, lane.Channel, "queued", "") {
				return ReviewProgress{}, invalidResponse()
			}
		}
	}
	return out, nil
}

func validNextReviewDetails(out NextReviews) bool {
	if out.RepositoryID < 0 || out.PolicyRevision < 0 {
		return false
	}
	seen := map[int64]bool{}
	for _, number := range out.Queue {
		if !validPullNumber(number) || seen[number] {
			return false
		}
		seen[number] = true
	}
	validPull := func(p NextReviewPull) bool {
		return validPullNumber(p.PullNumber) && p.HeadSHA != "" && validReviewSHA(p.HeadSHA) && p.BaseSHA != "" && validReviewSHA(p.BaseSHA) && strings.TrimSpace(p.BaseRef) != ""
	}
	for _, v := range out.Channels {
		if v.PullNumber != 0 && !validPullNumber(v.PullNumber) || v.BusyPullNumber != 0 && !validPullNumber(v.BusyPullNumber) ||
			v.State == "ready" && !validPull(NextReviewPull{PullNumber: v.PullNumber, HeadSHA: v.HeadSHA, BaseSHA: v.BaseSHA, BaseRef: v.BaseRef}) ||
			v.QueuedPriority != nil && !validPull(*v.QueuedPriority) {
			return false
		}
		for _, p := range v.FileLimitHolds {
			if !validPull(p) {
				return false
			}
		}
		for _, stamp := range []string{v.SourceObservedAt, v.CheckedAt, v.AccountRetryAt} {
			if stamp != "" && !validTimestamp(stamp) {
				return false
			}
		}
		if v.Selection != "" && !oneReviewOf(v.Selection, "manual", "automatic", "retained") ||
			v.AccountWait != "" && !oneReviewOf(v.AccountWait, "busy", "quota") {
			return false
		}
		if s := v.SourceProgress; s != nil && (s.VerifiedPullCount < 0 || s.QueuePullCount < s.VerifiedPullCount ||
			s.NextUnverifiedPullNumber != 0 && !validPullNumber(s.NextUnverifiedPullNumber)) {
			return false
		}
	}
	return true
}
