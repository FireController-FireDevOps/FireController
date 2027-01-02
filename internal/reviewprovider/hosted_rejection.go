package reviewprovider

import (
	"slices"
	"strings"
	"time"
)

// The complete snapshot and exact original trigger are already validated by
// ResolveHostedPublication. A rejection proves no completed review or credit.
func publicationRateLimited(snapshot HostedPublicationSnapshot, result HostedPublication, provider Author, closing time.Time) bool {
	return !publicationCommandRejected(snapshot, result, provider, closing, "Review rate limited.").IsZero()
}

func publicationSkipped(snapshot HostedPublicationSnapshot, result HostedPublication, provider Author, closing time.Time) bool {
	return !publicationCommandRejected(snapshot, result, provider, closing, "Review skipped.").IsZero()
}

func publicationCommandRejected(snapshot HostedPublicationSnapshot, result HostedPublication, provider Author, closing time.Time, outcome string) time.Time {
	inside := func(at time.Time) bool {
		return at.After(result.Trigger.CreatedAt) && (closing.IsZero() || at.Before(closing))
	}
	for _, review := range snapshot.Reviews {
		if publicationActor(review.Author, provider) && (review.State == "pending" || inside(review.SubmittedAt)) {
			return time.Time{}
		}
	}
	for _, comment := range snapshot.ReviewComments {
		if publicationActor(comment.Author, provider) && (inside(comment.CreatedAt) || inside(comment.UpdatedAt)) {
			return time.Time{}
		}
	}
	var refusedAt time.Time
	for _, comment := range snapshot.IssueComments {
		if !publicationActor(comment.Author, provider) || !inside(comment.UpdatedAt) {
			continue
		}
		if !inside(comment.CreatedAt) {
			// A standing summary carrying fresh completion proof contradicts a
			// claim that the command was rejected before execution.
			if _, ok := parseStandingZero(comment.Body); ok {
				return time.Time{}
			}
			continue
		}
		if !standingCommandReply(comment.Body, "⚠️ Action not completed", outcome) &&
			!standingCommandReply(comment.Body, "Action not completed", outcome) {
			return time.Time{}
		}
		if !refusedAt.IsZero() {
			return time.Time{}
		}
		refusedAt = comment.UpdatedAt
	}
	return refusedAt
}

// publicationChatLimited reports that CodeRabbit refused the trigger itself at
// the chat limit ("didn't process this message and won't process it later").
// Without this the attempt waits forever for a review that will never come
// (FireController #135, 8 Dec 2026). Only provider review activity between the
// trigger and that reply means the command ran; later activity (replies to
// routed threads, other reviews) cannot undo an explicit refusal.
func publicationChatLimited(snapshot HostedPublicationSnapshot, result HostedPublication, provider, posting Author, closing time.Time) bool {
	return publicationChatLimitedWithHistory(snapshot, result, provider, posting, closing, nil)
}

func publicationChatLimitedWithHistory(snapshot HostedPublicationSnapshot, result HostedPublication, provider, posting Author, closing time.Time, settled map[int64]PriorHostedRequest) bool {
	inside := func(at time.Time) bool {
		return at.After(result.Trigger.CreatedAt) && (closing.IsZero() || at.Before(closing))
	}
	// Match questions to refusals in time order. A later question cannot
	// explain an earlier refusal. The first unmatched reply is the first
	// point at which we can attribute a refusal to the review command.
	type refusal struct {
		createdAt time.Time
		updatedAt time.Time
		addressed bool
	}
	var refusals []refusal
	var own, other []time.Time
	for _, comment := range snapshot.IssueComments {
		if publicationActor(comment.Author, provider) {
			if !inside(comment.CreatedAt) || !inside(comment.UpdatedAt) {
				continue
			}
			if chat, login, _ := hostedChatLimit(comment.Body, comment.CreatedAt); chat && (login == "" || strings.EqualFold(login, posting.Login)) {
				refusals = append(refusals, refusal{comment.CreatedAt, comment.UpdatedAt, login != ""})
			}
		} else if publicationChatRequest(comment.Body) {
			if previous, ok := settled[comment.ID]; ok && exactPriorHostedRequest(comment, result.Trigger, posting, previous) {
				continue
			}
			// Only the exact recovered trigger is excluded. Equal timestamps
			// and older requests edited during or after the trigger window
			// do not establish an unambiguous refusal of this trigger.
			if comment.ID == result.Trigger.CommentID {
				continue
			}
			if comment.CreatedAt.Equal(result.Trigger.CreatedAt) ||
				comment.CreatedAt.Before(result.Trigger.CreatedAt) && !comment.UpdatedAt.Before(result.Trigger.CreatedAt) {
				return false
			}
			at := comment.CreatedAt
			if comment.CreatedAt.Before(result.Trigger.CreatedAt) {
				// An earlier question may still explain a current refusal. Its
				// current body is not proof of a question before its last edit.
				at = comment.UpdatedAt
				if at.After(result.Trigger.CreatedAt) && !inside(at) {
					continue
				}
			} else if !inside(comment.CreatedAt) || !inside(comment.UpdatedAt) {
				continue
			}
			if publicationActor(comment.Author, posting) {
				own = append(own, at)
			} else {
				other = append(other, at)
			}
		}
	}
	slices.SortFunc(refusals, func(a, b refusal) int { return a.createdAt.Compare(b.createdAt) })
	slices.SortFunc(own, time.Time.Compare)
	slices.SortFunc(other, time.Time.Compare)
	var refusedAt time.Time
	for _, reply := range refusals {
		// Preserve the poster's questions for replies naming that account
		// whenever another question could explain an unnamed refusal.
		if !reply.addressed && len(other) > 0 && !other[0].After(reply.createdAt) {
			other = other[1:]
		} else if len(own) > 0 && !own[0].After(reply.createdAt) {
			own = own[1:]
		} else {
			refusedAt = reply.updatedAt
			break
		}
	}
	if refusedAt.IsZero() {
		return false
	}
	before := func(at time.Time) bool { return at.After(result.Trigger.CreatedAt) && !at.After(refusedAt) }
	for _, review := range snapshot.Reviews {
		if publicationActor(review.Author, provider) && before(review.SubmittedAt) {
			return false
		}
	}
	for _, comment := range snapshot.ReviewComments {
		if publicationActor(comment.Author, provider) && (before(comment.CreatedAt) || before(comment.UpdatedAt)) {
			return false
		}
	}
	return true
}

// publicationChatRequest reports a comment that addresses CodeRabbit with
// anything but the allowance question, which the chat limit never refuses.
func publicationChatRequest(body string) bool {
	// CodeRabbit counts mentions inside code formatting as chat too.
	for line := range strings.SplitSeq(body, "\n") {
		if _, request, found := strings.Cut(strings.ToLower(line), "@coderabbitai"); found && strings.Join(strings.Fields(request), " ") != "rate limit" {
			return true
		}
	}
	return false
}
