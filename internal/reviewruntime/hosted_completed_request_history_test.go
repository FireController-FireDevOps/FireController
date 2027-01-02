package reviewruntime

import (
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestCompletedHostedSourceMatchesExactRetainedComment(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	posting := reviewprovider.Author{ID: 1, Login: "example", Kind: "User"}
	provider := reviewprovider.Author{ID: 2, Login: "example-bot", Kind: "Bot"}
	intent := func(letter string) reviewprovider.HostedTriggerIntent {
		return reviewprovider.HostedTriggerIntent{
			OperationID: "review_operation_" + strings.Repeat(letter, 32),
			AttemptID:   "review_attempt_" + strings.Repeat(letter, 32),
			HeadSHA:     strings.Repeat(letter, 40),
		}
	}
	comment := func(id int64, i reviewprovider.HostedTriggerIntent, created time.Time) reviewprovider.IssueComment {
		t.Helper()
		body, err := reviewprovider.HostedTriggerBody(i)
		if err != nil {
			t.Fatal(err)
		}
		return reviewprovider.IssueComment{ID: id, Body: body, Author: posting, CreatedAt: created, UpdatedAt: created}
	}
	priorIntent, currentIntent := intent("a"), intent("b")
	old := comment(10, priorIntent, at.Add(time.Second))
	recent := comment(11, currentIntent, at.Add(10*time.Second))
	prior := HostedCaptureRecord{
		RepositoryID: 3, Repository: "example/project", PullNumber: 4,
		Intent: priorIntent, PostingActor: posting, ProviderActor: provider, EarliestPosting: at,
		Snapshot: reviewprovider.HostedPublicationSnapshot{Complete: true, IssueComments: []reviewprovider.IssueComment{old}, ObservedAt: at.Add(5 * time.Second)},
	}
	current := HostedCaptureRecord{
		RepositoryID: prior.RepositoryID, Repository: prior.Repository, PullNumber: prior.PullNumber,
		Intent: currentIntent, PostingActor: posting, ProviderActor: provider, EarliestPosting: at.Add(9 * time.Second),
		Snapshot: reviewprovider.HostedPublicationSnapshot{Complete: true, IssueComments: []reviewprovider.IssueComment{old, recent}, ObservedAt: at.Add(11 * time.Second)},
	}
	link := reviewexec.RetainedCompletedHostedRequest{
		OperationID: priorIntent.OperationID, AttemptID: priorIntent.AttemptID, TriggerCommentID: old.ID,
		Anchor:     reviewexec.Anchor{RepositoryID: 3, Repository: "example/project", PullNumber: 4, CandidateSHA: priorIntent.HeadSHA},
		FinishedAt: at.Add(4 * time.Second),
	}
	if !completedHostedSourceMatches(link, prior, current) {
		t.Fatal("exact native command reference was not retained")
	}
	t.Run("different prior provider", func(t *testing.T) {
		different := prior
		different.ProviderActor.ID++
		if completedHostedSourceMatches(link, different, current) {
			t.Fatal("history from a different provider was represented as an exact source match")
		}
	})
	t.Run("finish after retained observation", func(t *testing.T) {
		late := link
		late.FinishedAt = prior.Snapshot.ObservedAt.Add(time.Second)
		if completedHostedSourceMatches(late, prior, current) {
			t.Fatal("completion beyond the retained observation was represented as an exact source match")
		}
	})
	current.Snapshot.Complete = false
	if completedHostedSourceMatches(link, prior, current) {
		t.Fatal("incomplete history was represented as an exact source match")
	}
}
