package reviewprovider

import (
	"strings"
	"testing"
	"time"
)

func TestHistoricalHostedRequestCandidatesRemainRefusalOnly(t *testing.T) {
	s, intent, poster, bot, earliest := standingTestFixture(t)
	trigger, reply := s.IssueComments[0], s.IssueComments[2]
	reply.Body = chatLimitReply(poster.Login)
	s.Reviews, s.ReviewComments = []HostedReview{}, []ReviewComment{}
	priorIntent := HostedTriggerIntent{
		OperationID: "review_operation_" + strings.Repeat("1", 32),
		AttemptID:   "review_attempt_" + strings.Repeat("2", 32),
		HeadSHA:     strings.Repeat("3", 40),
	}
	body, err := HostedTriggerBody(priorIntent)
	if err != nil {
		t.Fatal(err)
	}
	at := trigger.CreatedAt.Add(-time.Minute)
	prior := IssueComment{ID: 9002, Author: poster, Body: body, CreatedAt: at, UpdatedAt: at}
	s.IssueComments = []IssueComment{prior, trigger, reply}
	candidates := PriorHostedRequestsForRefusal(s, intent, poster, bot, earliest)
	if len(candidates) != 1 || candidates[0] != (PriorHostedRequest{CommentID: prior.ID, Intent: priorIntent}) {
		t.Fatalf("unexpected exact history candidates: %+v", candidates)
	}
	if HostedChatRefusalWithCompletedHistory(s, intent, poster, bot, earliest, nil) {
		t.Fatal("unverified historical request disappeared")
	}
	// A separately verified history reference only resolves the existing
	// refusal bookkeeping, never returns a positive review inventory.
	if !HostedChatRefusalWithCompletedHistory(s, intent, poster, bot, earliest, candidates) {
		t.Fatal("exact completed-reference fixture did not resolve refusal")
	}
	question := prior
	question.ID, question.Body = 9003, "@coderabbitai explain this"
	s.IssueComments = append(s.IssueComments, question)
	if HostedChatRefusalWithCompletedHistory(s, intent, poster, bot, earliest, candidates) {
		t.Fatal("unanswered ordinary question disappeared")
	}
}
