package reviewprovider

import (
	"regexp"
	"strings"
	"time"
)

const maxPriorHostedRequests = 16

var priorHostedRequestBody = regexp.MustCompile(`^@coderabbitai full review\n\n<!-- firecontroller-review-trigger v1 operation=(review_operation_[a-f0-9]{32}) attempt=(review_attempt_[a-f0-9]{32}) head=([a-f0-9]{40}) -->$`)

// PriorHostedRequest names an exact native command, not proof that it ended.
type PriorHostedRequest struct {
	CommentID int64
	Intent    HostedTriggerIntent
}

func exactPriorHostedRequest(comment IssueComment, trigger HostedTriggerRecovery, posting Author, request PriorHostedRequest) bool {
	body, err := HostedTriggerBody(request.Intent)
	return err == nil && request.CommentID == comment.ID && comment.ID > 0 && comment.ID != trigger.CommentID &&
		comment.CreatedAt.Before(trigger.CreatedAt) && comment.UpdatedAt.Equal(comment.CreatedAt) &&
		publicationActor(comment.Author, posting) && comment.Body == body
}

// PriorHostedRequestsForRefusal selects only exact, unchanged native commands
// from a complete current observation where a provider refusal may need more
// history. It is deliberately bounded; unexamined requests remain candidates
// for the existing ambiguity checks.
func PriorHostedRequestsForRefusal(snapshot HostedPublicationSnapshot, intent HostedTriggerIntent, posting, provider Author, earliest time.Time) []PriorHostedRequest {
	current, err := ResolveHostedPublication(snapshot, intent, posting, provider, earliest)
	if err != nil || current.State != "active" || current.Reason != "publication_not_proven" ||
		current.Trigger.State != "adopted" || current.CommandFinished || len(current.EligibleReviews) != 0 {
		return nil
	}
	closing := publicationClosingTime(snapshot, current.Trigger, posting, provider)
	inside := func(at time.Time) bool {
		return at.After(current.Trigger.CreatedAt) && (closing.IsZero() || at.Before(closing))
	}
	var hasRefusal bool
	for _, c := range snapshot.IssueComments {
		if !publicationActor(c.Author, provider) || !inside(c.CreatedAt) || !inside(c.UpdatedAt) {
			continue
		}
		if chat, login, _ := hostedChatLimit(c.Body, c.CreatedAt); chat && (login == "" || strings.EqualFold(login, posting.Login)) {
			hasRefusal = true
			break
		}
	}
	if !hasRefusal {
		return nil
	}
	var out []PriorHostedRequest
	for _, c := range snapshot.IssueComments {
		m := priorHostedRequestBody.FindStringSubmatch(c.Body)
		if m == nil {
			continue
		}
		prior := PriorHostedRequest{CommentID: c.ID, Intent: HostedTriggerIntent{OperationID: m[1], AttemptID: m[2], HeadSHA: m[3]}}
		if prior.Intent.AttemptID == intent.AttemptID || !exactPriorHostedRequest(c, current.Trigger, posting, prior) {
			continue
		}
		out = append(out, prior)
		if len(out) == maxPriorHostedRequests {
			break
		}
	}
	return out
}

// HostedChatRefusalWithCompletedHistory is refusal-only. The caller must have
// established each historical request through its immutable native completed
// attempt, evidence reference, raw capture, and current unchanged comment.
// It cannot produce review inventory, allowance, coverage, or completion.
func HostedChatRefusalWithCompletedHistory(snapshot HostedPublicationSnapshot, intent HostedTriggerIntent, posting, provider Author, earliest time.Time, completed []PriorHostedRequest) bool {
	if len(completed) == 0 || len(completed) > maxPriorHostedRequests {
		return false
	}
	current, err := ResolveHostedPublication(snapshot, intent, posting, provider, earliest)
	if err != nil || current.State != "active" || current.Reason != "publication_not_proven" ||
		current.Trigger.State != "adopted" || current.CommandFinished || len(current.EligibleReviews) != 0 {
		return false
	}
	candidates := PriorHostedRequestsForRefusal(snapshot, intent, posting, provider, earliest)
	settled := make(map[int64]PriorHostedRequest, len(completed))
	for _, previous := range completed {
		if _, duplicate := settled[previous.CommentID]; duplicate {
			return false
		}
		found := false
		for _, candidate := range candidates {
			if candidate == previous {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		settled[previous.CommentID] = previous
	}
	closing := publicationClosingTime(snapshot, current.Trigger, posting, provider)
	return publicationChatLimitedWithHistory(snapshot, current, provider, posting, closing, settled)
}
