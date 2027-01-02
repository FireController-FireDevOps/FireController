package reviewprovider

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func rateLimitedCommandReply() string {
	return "<!-- coderabbit-ai-generated:v1 -->\n\n<!-- This is an auto-generated reply by CodeRabbit -->\n<!-- CodeRabbit review command invocation: v2:" + strings.Repeat("c", 64) + " -->\n<details>\n<summary>⚠️ Action not completed</summary>\n<dl>\n<dd>\n\nReview rate limited.\n\n</dd>\n</dl>\n</details>"
}

func TestHostedRateLimitedReplyIsTerminalWithoutReviewCredit(t *testing.T) {
	for _, mode := range []string{"current", "crlf", "ci_bot_edit", "bot_command", "human_edit", "wrong_actor", "old", "duplicate", "extra_reply", "quoted", "fenced", "partial", "later_command", "pending_review", "finished_review", "unknown_markup", "missing_invocation"} {
		t.Run(mode, func(t *testing.T) {
			s, intent, poster, bot, earliest := standingTestFixture(t)
			s.Reviews, s.ReviewComments = []HostedReview{}, []ReviewComment{}
			s.IssueComments = []IssueComment{s.IssueComments[0], s.IssueComments[2]}
			s.IssueComments[1].Body = rateLimitedCommandReply()
			trigger := s.IssueComments[0].CreatedAt
			switch mode {
			case "crlf":
				s.IssueComments[1].Body = strings.ReplaceAll(s.IssueComments[1].Body, "\n", "\r\n")
			case "ci_bot_edit", "bot_command", "human_edit":
				author := Author{ID: 9002, Login: "ci-summary[bot]", Kind: "Bot"}
				body := "Updated CI summary"
				if mode == "bot_command" {
					body = "@coderabbitai full review"
				} else if mode == "human_edit" {
					author = poster
				}
				s.IssueComments = append(s.IssueComments, IssueComment{ID: 9002, Author: author, Body: body, CreatedAt: trigger.Add(-time.Minute), UpdatedAt: s.IssueComments[1].UpdatedAt})
			case "wrong_actor":
				s.IssueComments[1].Author = poster
			case "old":
				s.IssueComments[1].CreatedAt = trigger.Add(-time.Minute)
			case "duplicate", "extra_reply":
				other := s.IssueComments[1]
				other.ID++
				if mode == "extra_reply" {
					other.Body = "Still reviewing."
				}
				s.IssueComments = append(s.IssueComments, other)
			case "quoted":
				s.IssueComments[1].Body = "> " + strings.ReplaceAll(s.IssueComments[1].Body, "\n", "\n> ")
			case "fenced":
				s.IssueComments[1].Body = "```html\n" + s.IssueComments[1].Body + "\n```"
			case "partial":
				s.Complete = false
			case "later_command":
				at := trigger.Add(time.Nanosecond)
				s.IssueComments = append(s.IssueComments, IssueComment{ID: 9001, Author: poster, Body: "@coderabbitai full review", CreatedAt: at, UpdatedAt: at})
			case "pending_review":
				s.Reviews = []HostedReview{{ID: 9001, Author: bot, HeadSHA: intent.HeadSHA, State: "pending"}}
			case "finished_review":
				s.Reviews = []HostedReview{{ID: 9001, Author: bot, HeadSHA: intent.HeadSHA, State: "commented", SubmittedAt: s.IssueComments[1].CreatedAt, Body: "Unknown inventory"}}
			case "unknown_markup":
				s.IssueComments[1].Body = strings.Replace(s.IssueComments[1].Body, "<dd>", "<div>", 1)
			case "missing_invocation":
				s.IssueComments[1].Body = strings.Replace(s.IssueComments[1].Body, "v2:", "v3:", 1)
			}
			before := append([]IssueComment(nil), s.IssueComments...)
			got, err := ExtractHostedFindings(s, intent, poster, bot, earliest)
			wantLimited := mode == "current" || mode == "crlf" || mode == "ci_bot_edit"
			if err != nil || (got.Publication.State == "rate_limited") != wantLimited || got.Complete || len(got.Findings) != 0 || !got.Publication.FinishedAt.IsZero() || !reflect.DeepEqual(before, s.IssueComments) {
				t.Fatalf("rejection attribution or no-credit boundary: %+v %v", got, err)
			}
			if wantLimited && got.Reason != "hosted_review_rate_limited" {
				t.Fatal("missing terminal rejection reason", got.Reason)
			}
		})
	}
}

func TestHostedRateLimitedReplyDoesNotRequireBotReportBaseline(t *testing.T) {
	s, intent, poster, bot, earliest := standingTestFixture(t)
	s.Reviews, s.ReviewComments = []HostedReview{}, []ReviewComment{}
	s.IssueComments = []IssueComment{s.IssueComments[0], s.IssueComments[2]}
	s.IssueComments[1].Body = rateLimitedCommandReply()
	s, baseline := botRefreshFixture(s)
	for _, qualified := range []bool{true, false} {
		if !qualified {
			baseline.IssueComments[0].Author.Kind = "User"
		}
		got, err := ExtractHostedFindingsWithBaseline(s, baseline, intent, poster, bot, earliest)
		if err != nil || got.Publication.State != "rate_limited" || got.Complete || len(got.Findings) != 0 || !got.Publication.FinishedAt.IsZero() {
			t.Fatal("baseline rejection attribution or no-credit boundary", got, err)
		}
	}
}

// CodeRabbit can refuse the trigger itself at the chat limit (#135, 8 Dec
// 2026); the attempt must end instead of waiting for a review forever.
func TestHostedChatLimitedTriggerIsTerminal(t *testing.T) {
	for mode, want := range map[string]bool{"current": true, "other login": false, "before trigger": false, "review before reply": false, "later review": true, "wrong actor": false, "two separate questions refused": false, "later question only": true, "question refused": false, "question and trigger refused": true, "allowance question": true} {
		t.Run(mode, func(t *testing.T) {
			s, intent, poster, bot, earliest := standingTestFixture(t)
			s.Reviews, s.ReviewComments = []HostedReview{}, []ReviewComment{}
			s.IssueComments = []IssueComment{s.IssueComments[0], s.IssueComments[2]}
			login := poster.Login
			if mode == "other login" {
				login = "someone-else"
			}
			s.IssueComments[1].Body = chatLimitReply(login) + "\n\nCodeRabbit didn't process this message and won't process it later."
			switch mode {
			case "before trigger":
				s.IssueComments[1].CreatedAt = s.IssueComments[0].CreatedAt.Add(-time.Minute)
				s.IssueComments[1].UpdatedAt = s.IssueComments[1].CreatedAt
			case "review before reply", "later review":
				at := s.IssueComments[1].CreatedAt.Add(-time.Nanosecond)
				if mode == "later review" {
					at = s.IssueComments[1].UpdatedAt.Add(time.Nanosecond)
				}
				s.Reviews = []HostedReview{{ID: 9001, Author: bot, HeadSHA: intent.HeadSHA, State: "commented", SubmittedAt: at, Body: "Reply in a routed thread"}}
			case "wrong actor":
				s.IssueComments[1].Author = poster
			case "two separate questions refused", "later question only", "question refused", "question and trigger refused", "allowance question":
				at := s.IssueComments[1].CreatedAt.Add(-time.Nanosecond)
				question := IssueComment{ID: 9002, Author: poster, Body: "@coderabbitai explain this change", CreatedAt: at, UpdatedAt: at}
				if mode == "allowance question" {
					question.Body = "@coderabbitai rate limit"
				}
				if mode != "later question only" {
					s.IssueComments = append(s.IssueComments, question)
				}
				if mode == "two separate questions refused" || mode == "later question only" {
					first := s.IssueComments[1]
					second := first
					second.ID, second.CreatedAt = 9003, first.CreatedAt.Add(2*time.Nanosecond)
					second.UpdatedAt = second.CreatedAt
					question.ID, question.CreatedAt = 9004, first.CreatedAt.Add(time.Nanosecond)
					question.UpdatedAt = question.CreatedAt
					s.IssueComments = append(s.IssueComments, second, question)
				}
				if mode == "question and trigger refused" {
					second := s.IssueComments[1]
					second.ID = 9003
					s.IssueComments = append(s.IssueComments, second)
				}
			}
			got, err := ExtractHostedFindings(s, intent, poster, bot, earliest)
			if err != nil || (got.Publication.State == "rate_limited") != want || got.Complete || len(got.Findings) != 0 {
				t.Fatalf("chat-limited trigger: %+v %v", got.Publication, err)
			}
			if want && got.Reason != "hosted_review_rate_limited" {
				t.Fatal(got.Reason)
			}
		})
	}
}

func TestHostedChatRefusalAttribution(t *testing.T) {
	s, _, poster, bot, _ := standingTestFixture(t)
	trigger, reply := s.IssueComments[0], s.IssueComments[2]
	result := HostedPublication{Trigger: HostedTriggerRecovery{CreatedAt: trigger.CreatedAt}}
	reply.Body = chatLimitReply(poster.Login)
	at := trigger.CreatedAt.Add(time.Millisecond)
	question := IssueComment{ID: 9002, Author: poster, Body: "@coderabbitai explain this", CreatedAt: at, UpdatedAt: at}
	other := question
	other.ID, other.Author = 9003, Author{ID: 9004, Kind: "User", Login: "someone-else"}
	unnamed := reply
	unnamed.ID, unnamed.Body = 9005, hostedChatLimitHeading+"Please wait **5 minutes**"
	unnamed.UpdatedAt = unnamed.CreatedAt
	prior := question
	prior.CreatedAt, prior.UpdatedAt = trigger.CreatedAt.Add(-time.Millisecond), trigger.CreatedAt.Add(-time.Millisecond)
	priorOther := other
	priorOther.CreatedAt, priorOther.UpdatedAt = prior.CreatedAt, prior.UpdatedAt
	fenced := question
	fenced.Body = "```text\n" + question.Body + "\n```"
	between := reply.CreatedAt.Add(time.Second)
	later := question
	later.CreatedAt, later.UpdatedAt = reply.UpdatedAt.Add(time.Nanosecond), reply.UpdatedAt.Add(time.Nanosecond)
	laterEditedReply := reply
	laterEditedReply.UpdatedAt = later.UpdatedAt.Add(time.Second)
	for _, tc := range []struct {
		name     string
		comments []IssueComment
		close    time.Time
		review   bool
		want     bool
	}{
		{"code mention", []IssueComment{reply, fenced}, time.Time{}, false, false},
		{"other author", []IssueComment{reply, other}, time.Time{}, false, true},
		{"earlier own question", []IssueComment{prior, reply}, time.Time{}, false, false},
		{"earlier other question", []IssueComment{priorOther, unnamed}, time.Time{}, false, false},
		{"question after refusal", []IssueComment{later, reply}, time.Time{}, false, true},
		{"question after original reply before edit", []IssueComment{later, laterEditedReply}, time.Time{}, false, true},
		{"unnamed reply", []IssueComment{unnamed, other}, time.Time{}, false, false},
		{"mixed replies", []IssueComment{reply, question, unnamed, other}, time.Time{}, false, false},
		{"edit after close", []IssueComment{reply}, between, false, false},
		{"review before edit", []IssueComment{reply}, time.Time{}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := s
			snapshot.IssueComments = tc.comments
			if tc.review {
				snapshot.Reviews = []HostedReview{{Author: bot, SubmittedAt: between}}
			}
			if got := publicationChatLimited(snapshot, result, bot, poster, tc.close); got != tc.want {
				t.Fatalf("trigger refused = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHostedChatRefusalAccountsForReviewCommentActivity(t *testing.T) {
	s, _, poster, bot, _ := standingTestFixture(t)
	trigger, reply := s.IssueComments[0], s.IssueComments[2]
	result := HostedPublication{Trigger: HostedTriggerRecovery{CreatedAt: trigger.CreatedAt}}
	reply.Body = chatLimitReply(poster.Login)
	s.IssueComments = []IssueComment{reply}
	s.Reviews = nil
	for _, tc := range []struct {
		name string
		at   time.Time
		want bool
	}{
		{"prior activity", trigger.CreatedAt.Add(-time.Second), true},
		{"activity within window", reply.CreatedAt, false},
		{"activity after refusal", reply.UpdatedAt.Add(time.Second), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := s
			snapshot.ReviewComments = []ReviewComment{{
				Author: bot, CreatedAt: trigger.CreatedAt.Add(-time.Minute), UpdatedAt: tc.at,
			}}
			if got := publicationChatLimited(snapshot, result, bot, poster, time.Time{}); got != tc.want {
				t.Fatalf("terminal refusal = %v, want %v", got, tc.want)
			}
		})
	}
}
