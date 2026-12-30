package reviewruntime

import (
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// The raw view keeps only the provider's own comments since the review could
// first be requested, verbatim, with file and line for inline roots.
func TestHostedUnreadCommentsSelectsProviderCommentsSinceTrigger(t *testing.T) {
	since := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	bot := reviewprovider.Author{ID: 7, Login: "coderabbitai[bot]", Kind: "Bot"}
	human := reviewprovider.Author{ID: 8, Login: "ben", Kind: "User"}
	line, start := int64(42), int64(40)
	record := HostedCaptureRecord{ProviderActor: bot, EarliestPosting: since, Snapshot: reviewprovider.HostedPublicationSnapshot{
		IssueComments: []reviewprovider.IssueComment{
			{ID: 1, Body: "old summary", Author: bot, CreatedAt: since.Add(-time.Hour), UpdatedAt: since.Add(-time.Hour)},
			{ID: 2, Body: "edited summary", Author: bot, CreatedAt: since.Add(-time.Hour), UpdatedAt: since.Add(time.Minute)},
			{ID: 3, Body: "@coderabbitai review", Author: human, CreatedAt: since, UpdatedAt: since},
		},
		Reviews: []reviewprovider.HostedReview{{ID: 10, Body: "**Actionable comments posted: 1**", Author: bot, SubmittedAt: since.Add(2 * time.Minute)}},
		ReviewComments: []reviewprovider.ReviewComment{
			{ID: 20, ReviewID: 10, Body: "_⚠️ Potential issue_ new layout", Author: bot, Path: "a.go", Line: &line, StartLine: &start, CreatedAt: since.Add(2 * time.Minute)},
			{ID: 21, ReviewID: 10, InReplyToID: 20, Body: "reply", Author: bot, Path: "a.go", CreatedAt: since.Add(3 * time.Minute)},
			{ID: 22, Body: strings.Repeat("é", hostedUnreadBodyLimit), Author: bot, Path: "b.go", CreatedAt: since.Add(4 * time.Minute)},
		},
	}}
	got := HostedUnreadComments(record)
	if len(got) != 4 {
		t.Fatalf("comments = %+v", got)
	}
	if got[0].CommentID != 2 || got[0].Kind != "pr_comment" || got[0].Body != "edited summary" {
		t.Fatalf("summary = %+v", got[0])
	}
	if got[1].Kind != "review" || got[1].ReviewID != 10 {
		t.Fatalf("review = %+v", got[1])
	}
	if got[2].Kind != "inline" || got[2].Path != "a.go" || got[2].Line != 42 || got[2].StartLine != 40 || got[2].Truncated {
		t.Fatalf("inline = %+v", got[2])
	}
	if !got[3].Truncated || len(got[3].Body) > hostedUnreadBodyLimit || !strings.HasPrefix(got[3].Body, "é") || strings.ContainsRune(got[3].Body, '�') {
		t.Fatalf("long body not cut on a rune boundary: truncated=%v len=%d", got[3].Truncated, len(got[3].Body))
	}
}

func TestHostedUnreadCommentsChronologicalWithStableTies(t *testing.T) {
	whole := time.Date(2026, 12, 13, 14, 30, 0, 0, time.UTC)
	fraction := whole.Add(100 * time.Millisecond)
	actor := reviewprovider.Author{ID: 123, Kind: "Bot"}
	record := HostedCaptureRecord{
		ProviderActor: actor, EarliestPosting: whole.Add(-time.Second),
		Snapshot: reviewprovider.HostedPublicationSnapshot{
			IssueComments: []reviewprovider.IssueComment{
				{ID: 11, Author: actor, CreatedAt: fraction, UpdatedAt: fraction, Body: "Later detail"},
				{ID: 12, Author: actor, CreatedAt: whole, UpdatedAt: whole, Body: "Earlier summary"},
			},
			Reviews: []reviewprovider.HostedReview{
				{ID: 13, Author: actor, SubmittedAt: whole.In(time.FixedZone("fixture", 13*60*60)), Body: "Review at same instant"},
			},
		},
	}
	got := HostedUnreadComments(record)
	if len(got) != 3 || got[0].CommentID != 12 || got[1].CommentID != 13 || got[2].CommentID != 11 {
		t.Fatalf("retained comments out of order: %+v", got)
	}
	if got[0].CreatedAt != whole.Format(time.RFC3339Nano) || got[1].CreatedAt != got[0].CreatedAt || got[2].CreatedAt != fraction.Format(time.RFC3339Nano) {
		t.Fatalf("retained timestamp wire format changed: %+v", got)
	}
}

func TestHostedUnreadCommentsUseOriginalCoordinatesAsPair(t *testing.T) {
	actor := reviewprovider.Author{ID: 123, Kind: "Bot"}
	originalStart, originalLine, currentStart, currentLine := int64(18), int64(21), int64(12), int64(15)
	record := HostedCaptureRecord{
		ProviderActor: actor,
		Snapshot: reviewprovider.HostedPublicationSnapshot{
			ReviewComments: []reviewprovider.ReviewComment{
				{ID: 1, Author: actor, Path: "source.go", OriginalStartLine: &originalStart, OriginalLine: &originalLine, StartLine: &currentStart, Line: &currentLine},
				{ID: 2, Author: actor, Path: "source.go", StartLine: &currentStart, Line: &currentLine},
				{ID: 3, Author: actor, Path: "source.go", OriginalLine: &originalLine, StartLine: &currentStart, Line: &currentLine},
			},
		},
	}
	got := HostedUnreadComments(record)
	if len(got) != 3 || got[0].StartLine != 18 || got[0].Line != 21 || got[1].StartLine != 12 || got[1].Line != 15 || got[2].StartLine != 0 || got[2].Line != 21 {
		t.Fatalf("retained coordinates were not selected from one revision: %+v", got)
	}
}

func TestHostedUnreadCommentsUseRecoveredTriggerAndOriginalHead(t *testing.T) {
	_, record := hostedCaptureFixture(t)
	trigger := record.Snapshot.IssueComments[0].CreatedAt
	record.EarliestPosting = trigger.Add(5 * time.Second)
	record.FinishedAt = trigger.Add(8 * time.Second)
	record.Snapshot.ObservedAt = trigger.Add(7 * time.Second)
	snapshot := &record.Snapshot
	snapshot.IssueComments = append(snapshot.IssueComments, reviewprovider.IssueComment{
		ID: 101, Body: "Prior summary", Author: record.ProviderActor, CreatedAt: trigger.Add(-time.Second), UpdatedAt: trigger.Add(-time.Second),
	}, reviewprovider.IssueComment{
		ID: 102, Body: "Current summary", Author: record.ProviderActor, CreatedAt: trigger, UpdatedAt: trigger,
	})
	newHead := strings.Repeat("d", 40)
	originalLine, movedLine := int64(7), int64(14)
	snapshot.ReviewComments[0].OriginalLine, snapshot.ReviewComments[0].Line = &originalLine, &movedLine
	snapshot.ReviewComments[0].HeadSHA = newHead
	nextReview := snapshot.Reviews[0]
	nextReview.ID, nextReview.HeadSHA = 201, newHead
	snapshot.Reviews = append(snapshot.Reviews, nextReview)
	nextRoot := snapshot.ReviewComments[0]
	nextRoot.ID, nextRoot.ReviewID, nextRoot.OriginalHeadSHA, nextRoot.HeadSHA = 301, 201, newHead, newHead
	snapshot.ReviewComments = append(snapshot.ReviewComments, nextRoot)
	got := HostedUnreadComments(record)
	if len(got) != 3 || got[0].CommentID != 102 || got[1].CommentID != 200 || got[2].CommentID != 300 || got[2].Line != 7 {
		t.Fatalf("unexpected unread comment selection: %+v", got)
	}
}
