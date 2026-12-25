package reviewruntime

import (
	"context"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const hostedUnreadBodyLimit = 64 << 10

// HostedUnreadReader lists the provider's own comments in the latest retained
// capture of an unread Hosted review, verbatim. It parses nothing, so it works
// whatever layout the provider used; the agent reads them by hand.
func HostedUnreadReader(captures *HostedCaptureStore) reviewexec.HostedUnreadReader {
	return func(ctx context.Context, engine *reviewexec.Engine, project, attemptID string) ([]reviewexec.HostedUnreadComment, error) {
		observations, err := engine.ReadHostedObservations(ctx, project, attemptID)
		if err != nil {
			return nil, err
		}
		if len(observations) == 0 {
			return nil, core.Fail("hosted_unread_capture_missing", "No retained capture exists for this Hosted review.", 409)
		}
		in := observations[len(observations)-1].Input
		if in.Kind != "" {
			return nil, core.Fail("hosted_unread_capture_missing", "The latest retained observation of this Hosted review is not a review capture.", 409)
		}
		record, err := captures.Read(ctx, attemptID, CaptureReference{ID: in.CaptureID, SHA256: in.CaptureSHA256, Bytes: in.CaptureBytes})
		if err != nil {
			return nil, err
		}
		return HostedUnreadComments(record), nil
	}
}

// HostedUnreadComments selects the provider's comments made since the review
// could first have been requested: the summary and other PR comments, review
// bodies, and inline root comments with their file and line.
func HostedUnreadComments(record HostedCaptureRecord) []reviewexec.HostedUnreadComment {
	provider, since := record.ProviderActor, record.EarliestPosting
	trigger, err := reviewprovider.RecoverHostedTrigger(record.Snapshot.IssueComments, record.Snapshot.Complete, record.Intent, record.PostingActor, record.EarliestPosting, record.Snapshot.ObservedAt)
	if err == nil && trigger.State == "adopted" {
		since = trigger.CreatedAt
	}
	head := record.Intent.HeadSHA
	mine := func(a reviewprovider.Author) bool { return a.ID == provider.ID && a.Kind == provider.Kind }
	stamp := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	type datedComment struct {
		comment reviewexec.HostedUnreadComment
		created time.Time
	}
	var comments []datedComment
	add := func(c reviewexec.HostedUnreadComment, created time.Time, body string) {
		c.CreatedAt = stamp(created)
		c.Body, c.Truncated = clipUnread(body)
		comments = append(comments, datedComment{c, created})
	}
	snapshot := record.Snapshot
	for _, c := range snapshot.IssueComments {
		if mine(c.Author) && !c.UpdatedAt.Before(since) {
			add(reviewexec.HostedUnreadComment{Kind: "pr_comment", CommentID: c.ID, UpdatedAt: stamp(c.UpdatedAt)}, c.CreatedAt, c.Body)
		}
	}
	for _, r := range snapshot.Reviews {
		if mine(r.Author) && r.HeadSHA == head && !r.SubmittedAt.Before(since) && r.Body != "" {
			add(reviewexec.HostedUnreadComment{Kind: "review", CommentID: r.ID, ReviewID: r.ID}, r.SubmittedAt, r.Body)
		}
	}
	for _, c := range snapshot.ReviewComments {
		if !mine(c.Author) || c.OriginalHeadSHA != head || c.InReplyToID != 0 || c.CreatedAt.Before(since) {
			continue
		}
		item := reviewexec.HostedUnreadComment{Kind: "inline", CommentID: c.ID, ReviewID: c.ReviewID, Path: c.Path, UpdatedAt: stamp(c.UpdatedAt)}
		// Unread comments are returned against the operation's original head.
		start, line := c.OriginalStartLine, c.OriginalLine
		if start == nil && line == nil && c.HeadSHA == head {
			start, line = c.StartLine, c.Line
		}
		if line != nil {
			item.Line = *line
		}
		if start != nil {
			item.StartLine = *start
		}
		add(item, c.CreatedAt, c.Body)
	}
	sort.SliceStable(comments, func(i, j int) bool {
		left, right := comments[i].created, comments[j].created
		// Keep unspecified timestamps first, as with the original empty wire value.
		if left.IsZero() || right.IsZero() {
			return left.IsZero() && !right.IsZero()
		}
		return left.Before(right)
	})
	var out []reviewexec.HostedUnreadComment
	for _, item := range comments {
		out = append(out, item.comment)
	}
	return out
}

func clipUnread(body string) (string, bool) {
	if len(body) <= hostedUnreadBodyLimit {
		return body, false
	}
	cut := hostedUnreadBodyLimit
	for cut > 0 && !utf8.RuneStart(body[cut]) {
		cut--
	}
	return body[:cut], true
}
