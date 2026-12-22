package reviewruntime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// holdReplyPending runs preparation with no CodeRabbit reply in the bounded
// window and records the resulting hold the way the supervisor does.
func holdReplyPending(t *testing.T, f *hostedDriverFixture) reviewexec.Operation {
	t.Helper()
	f.provider.delay = 1000
	op, a, c := f.startHosted(t)
	_, err := f.hosted.Prepare(t.Context(), op, c, a)
	var refusal *core.Error
	if !errors.As(err, &refusal) || refusal.Details.(map[string]string)["reason"] != reviewexec.HostedReplyWaitReason {
		t.Fatal("expected reply-pending hold", err)
	}
	if _, err := f.engine.Advance(t.Context(), f.project, a.ID, a.Revision, "held", reviewexec.HostedReplyWaitReason, ""); err != nil {
		t.Fatal(err)
	}
	return op
}

func replyWaitRow(t *testing.T, f *hostedDriverFixture, op string) (state string, checks int64, replacement, outcome string) {
	t.Helper()
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT state,checks,replacement_operation_id,outcome FROM review_hosted_reply_waits WHERE operation_id=?`, op).Scan(&state, &checks, &replacement, &outcome); err != nil {
		t.Fatal(err)
	}
	return
}

func makeReplyCheckDue(t *testing.T, f *hostedDriverFixture, op string) {
	t.Helper()
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits SET next_check_at=? WHERE operation_id=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), op); err != nil {
		t.Fatal(err)
	}
}

func TestHostedReplyWaitRechecksWithoutRepostAndFilesOneReplacement(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	queries, histories := f.provider.queries, f.provider.histories

	// Adoption starts the wait; the first check is not due yet.
	f.hosted.checkReplyWaits(t.Context())
	if state, checks, _, _ := replyWaitRow(t, f, op.ID); state != "waiting" || checks != 0 || f.provider.histories != histories {
		t.Fatal("wait not adopted or checked early", state, checks)
	}

	// A fresh request for the same head attaches to the wait instead of posting.
	_, err := f.engine.Enqueue(t.Context(), f.scope(t, f.writer, false), "second-request", reviewexec.Request{ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "hosted", HeadSHA: f.headSHA})
	var refusal *core.Error
	if !errors.As(err, &refusal) || refusal.Code != "hosted_allowance_reply_waiting" || refusal.Details.(map[string]string)["operation_id"] != op.ID {
		t.Fatal("new request was not held behind the reply wait", err)
	}

	// Still no reply: one read, backoff, no post.
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	if state, checks, _, _ := replyWaitRow(t, f, op.ID); state != "waiting" || checks != 1 || f.provider.queries != queries {
		t.Fatal("no-reply check changed state or reposted", state, checks)
	}

	// CodeRabbit answers late: one replacement request, still no new post.
	f.provider.delay = 0
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	state, _, replacement, outcome := replyWaitRow(t, f, op.ID)
	if state != "replied" || replacement == "" || outcome != "" || f.provider.queries != queries || f.provider.reviews != 0 {
		t.Fatal("late reply did not file exactly one replacement", state, replacement, outcome)
	}
	queued, err := f.engine.ReadOperation(t.Context(), f.scope(t, f.writer, false), replacement)
	if err != nil || queued.State != "queued" || queued.HeadSHA != f.headSHA || queued.Channel != "hosted" {
		t.Fatal("replacement is not an ordinary queued request", queued, err)
	}

	// A duplicate pass (restart, duplicate reply) files nothing more.
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	var count int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM review_operations WHERE pull_number=2 AND channel='hosted'`).Scan(&count); err != nil || count != 2 {
		t.Fatal("duplicate replacement", count, err)
	}
}

type renamedReplyWaitProvider struct {
	*driverHostedProvider
	pullReads, commentReads int
}

func (p *renamedReplyWaitProvider) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	p.t.Fatal("reply observation must use the locally validated repository binding")
	return reviewprovider.Repository{}, nil
}

func (p *renamedReplyWaitProvider) Pull(ctx context.Context, repo string, number int64) (reviewprovider.Pull, error) {
	p.pullReads++
	if repo != "owner/renamed" {
		p.t.Fatal("pull read used the historical name", repo)
	}
	return p.driverHostedProvider.Pull(ctx, repo, number)
}

func (p *renamedReplyWaitProvider) IssueComments(ctx context.Context, repo string, number int64) ([]reviewprovider.IssueComment, error) {
	p.commentReads++
	if repo != "owner/renamed" {
		p.t.Fatal("comment read used the historical name", repo)
	}
	return p.driverHostedProvider.IssueComments(ctx, "owner/repo", number)
}

func TestHostedReplyWaitReadsRenamedRepositoryFromLocalSameIDBinding(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	f.hosted.checkReplyWaits(t.Context()) // adopt the waiting query
	// Model the validated project repository rename without any provider call.
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE projects SET repository='owner/renamed' WHERE id=?`, f.project); err != nil {
		t.Fatal(err)
	}
	p := &renamedReplyWaitProvider{driverHostedProvider: f.provider}
	f.hosted.provider = p
	f.provider.delay = 0
	queries := f.provider.queries
	makeReplyCheckDue(t, f, op.ID)

	due, err := f.engine.DueHostedReplyChecks(t.Context(), f.hosted.capability.ID)
	if err != nil || len(due) != 1 || due[0].Query.Anchor.Repository != "owner/repo" || due[0].Repository != "owner/renamed" {
		t.Fatal("current destination or retained query identity changed", due, err)
	}
	f.hosted.checkReplyWaits(t.Context())
	state, _, replacement, outcome := replyWaitRow(t, f, op.ID)
	if state != "replied" || replacement == "" || outcome != "" || p.pullReads != 1 || p.commentReads != 1 || f.provider.queries != queries || f.provider.reviews != 0 {
		t.Fatal("renamed wait did not observe a single reply without reposting", state, replacement, outcome, p.pullReads, p.commentReads)
	}
}

// 12 Dec 2026 (#168): CodeRabbit answered in new wording. The hold must keep
// re-reading the same query so a deployed grammar fix releases it unaided.
func TestHostedReplyWaitResumesUnsupportedReplyAfterGrammarFix(t *testing.T) {
	f := newHostedDriverFixture(t)
	f.provider.delay = 0
	f.provider.reply = "Status is not available."
	op, a, c := f.startHosted(t)
	_, err := f.hosted.Prepare(t.Context(), op, c, a)
	var refusal *core.Error
	if !errors.As(err, &refusal) || refusal.Details.(map[string]string)["reason"] != reviewexec.HostedReplyWaitReason {
		t.Fatal("unsupported reply was not held as reply-pending", err)
	}
	if _, err := f.engine.Advance(t.Context(), f.project, a.ID, a.Revision, "held", reviewexec.HostedReplyWaitReason, ""); err != nil {
		t.Fatal(err)
	}
	queries := f.provider.queries
	f.hosted.checkReplyWaits(t.Context())
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	if state, checks, _, _ := replyWaitRow(t, f, op.ID); state != "waiting" || checks != 1 {
		t.Fatal("unreadable reply ended the wait", state, checks)
	}
	// A grammar fix now reads the same reply, modelled as its stored bytes
	// becoming the supported sentence (same ID and timestamps, not an edit).
	if len(f.provider.comments) != 2 {
		t.Fatal("unexpected reply fixture", len(f.provider.comments))
	}
	f.provider.comments[1].Body = runtimeAllowanceAvailable
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	if state, _, replacement, _ := replyWaitRow(t, f, op.ID); state != "replied" || replacement == "" || f.provider.queries != queries {
		t.Fatal("readable reply did not file one replacement without reposting", state, replacement)
	}
}

func TestHostedReplyWaitEndsOnHeadChangeDeadlineAndAbandon(t *testing.T) {
	t.Run("head_changed", func(t *testing.T) {
		f := newHostedDriverFixture(t)
		op := holdReplyPending(t, f)
		f.hosted.checkReplyWaits(t.Context())
		pull := f.reader.pulls[2]
		pull.HeadSHA = "c0ffee0000000000000000000000000000000000"
		f.reader.pulls[2] = pull
		makeReplyCheckDue(t, f, op.ID)
		f.hosted.checkReplyWaits(t.Context())
		if state, _, replacement, outcome := replyWaitRow(t, f, op.ID); state != "superseded" || outcome != "head_changed" || replacement != "" {
			t.Fatal("head change did not supersede", state, outcome)
		}
	})
	t.Run("deadline", func(t *testing.T) {
		f := newHostedDriverFixture(t)
		op := holdReplyPending(t, f)
		f.hosted.checkReplyWaits(t.Context())
		if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits SET deadline_at=? WHERE operation_id=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), op.ID); err != nil {
			t.Fatal(err)
		}
		makeReplyCheckDue(t, f, op.ID)
		f.hosted.checkReplyWaits(t.Context())
		// The first unanswered wait re-asks once with a fresh request.
		if state, _, replacement, outcome := replyWaitRow(t, f, op.ID); state != "expired" || outcome != "no_reply_reasked" || replacement == "" {
			t.Fatal("deadline did not expire the wait with one re-ask", state, outcome, replacement)
		}
	})
	t.Run("deadline_after_reask", func(t *testing.T) {
		f := newHostedDriverFixture(t)
		op := holdReplyPending(t, f)
		f.hosted.checkReplyWaits(t.Context())
		// This wait is itself the re-ask of an earlier unanswered one.
		conn, err := f.store.DB().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.ExecContext(t.Context(), `PRAGMA foreign_keys=OFF`); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), `INSERT INTO review_hosted_reply_waits(operation_id,project_id,attempt_id,pull_number,head_sha,capability_fingerprint,generation,state,checks,next_check_at,deadline_at,outcome,replacement_operation_id,updated_at) SELECT 'review_operation_earlier',project_id,attempt_id,pull_number,head_sha,capability_fingerprint,0,'expired',0,next_check_at,deadline_at,'no_reply_reasked',operation_id,updated_at FROM review_hosted_reply_waits WHERE operation_id=?`, op.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(t.Context(), `PRAGMA foreign_keys=ON`); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits SET deadline_at=? WHERE operation_id=?`, time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano), op.ID); err != nil {
			t.Fatal(err)
		}
		makeReplyCheckDue(t, f, op.ID)
		f.hosted.checkReplyWaits(t.Context())
		if state, _, replacement, outcome := replyWaitRow(t, f, op.ID); state != "expired" || outcome != "no_reply" || replacement != "" {
			t.Fatal("second unanswered wait re-asked again instead of alerting", state, outcome, replacement)
		}
		// The ended chain is an owned blocked-review condition, not an operator fault.
		tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		pulls, err := reviewexec.BlockedPulls(t.Context(), tx, time.Now())
		if err != nil || len(pulls) != 1 || pulls[0].PullNumber != 2 || pulls[0].Reason != reviewexec.HostedReplyWaitReason || pulls[0].Head != f.headSHA {
			t.Fatal("ended reply-wait chain is not a blocked review", pulls, err)
		}
		var faults int
		if err := tx.QueryRowContext(t.Context(), `SELECT count(*) FROM review_operations o WHERE o.id=? AND `+reviewexec.FaultStopSQL("o"), op.ID).Scan(&faults); err != nil || faults != 0 {
			t.Fatal("ended reply-wait chain still counts as an operator fault", faults, err)
		}
	})
	t.Run("abandon", func(t *testing.T) {
		f := newHostedDriverFixture(t)
		op := holdReplyPending(t, f)
		f.hosted.checkReplyWaits(t.Context())
		held, err := f.engine.ReadOperation(t.Context(), f.scope(t, f.writer, false), op.ID)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := f.engine.ControlOperation(t.Context(), f.scope(t, f.writer, false), "abandon", op.ID, reviewexec.OperationControl{ExpectedRevision: held.Revision, Action: "abandon_reply_wait"})
		var receipt reviewexec.OperationControlReceipt
		if err != nil || json.Unmarshal(raw, &receipt) != nil || receipt.State != "held" || receipt.Revision != held.Revision {
			t.Fatal("abandon receipt", string(raw), err)
		}
		if state, _, _, _ := replyWaitRow(t, f, op.ID); state != "abandoned" {
			t.Fatal("wait not abandoned", state)
		}
		if _, err := f.engine.Enqueue(t.Context(), f.scope(t, f.writer, false), "after-abandon", reviewexec.Request{ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "hosted", HeadSHA: f.headSHA}); err != nil {
			t.Fatal("fresh request refused after abandon", err)
		}
	})
}

// A request that arrives before the periodic adoption must still be held
// behind the reply wait: FireMUD #3445 posted a second allowance query per
// head about a minute after each hold (8 Dec 2026).
func TestHostedReplyWaitHoldsRequestBeforePeriodicAdoption(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	_, err := f.engine.Enqueue(t.Context(), f.scope(t, f.writer, false), "early-request", reviewexec.Request{ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "hosted", HeadSHA: f.headSHA})
	var refusal *core.Error
	if !errors.As(err, &refusal) || refusal.Code != "hosted_allowance_reply_waiting" || refusal.Details.(map[string]string)["operation_id"] != op.ID {
		t.Fatal("request before adoption was not held behind the reply wait", err)
	}
}

// A late reply that states a cooldown defers the replacement until it ends
// instead of posting another query at once (FireController #154, 8 Dec 2026).
func TestHostedReplyWaitHonoursStatedCooldown(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	queries := f.provider.queries
	f.hosted.checkReplyWaits(t.Context())
	f.provider.reply = "<!-- coderabbit-ai-generated:v1 -->\n\n<!-- This is an auto-generated reply by CodeRabbit -->\n@someone I'll check your CodeRabbit review quota.\n\nYour [plan](https://docs.coderabbit.ai/management/plans) includes PR reviews subject to [rate limits](https://docs.coderabbit.ai/management/plans#rate-limits). More reviews will be available in 11 minutes."
	f.provider.delay = 0
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	state, checks, replacement, _ := replyWaitRow(t, f, op.ID)
	if state != "waiting" || replacement != "" || checks != 1 || f.provider.queries != queries {
		t.Fatal("stated cooldown did not defer the replacement", state, checks, replacement)
	}
	var next string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT next_check_at FROM review_hosted_reply_waits WHERE operation_id=?`, op.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if at, _ := time.Parse(time.RFC3339Nano, next); at.Before(time.Now().Add(11 * time.Minute)) {
		t.Fatal("next check before the stated cooldown", next)
	}
	// Once the stated wait has passed, exactly one replacement is filed
	// (simulated by a reply whose wait is already over).
	makeReplyCheckDue(t, f, op.ID)
	reply := &f.provider.comments[len(f.provider.comments)-1]
	reply.Body = strings.Replace(reply.Body, "More reviews will be available in 11 minutes.", "Reviews are available now.", 1)
	f.hosted.checkReplyWaits(t.Context())
	if state, _, replacement, _ := replyWaitRow(t, f, op.ID); state != "replied" || replacement == "" {
		t.Fatal("replacement not filed after the cooldown", state, replacement)
	}
}

// A reply posted after a newer command cannot be attributed to the waiting
// query (it may answer the newer one), so it never files a replacement.
func TestHostedReplyWaitIgnoresReplyAfterNewerCommand(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	f.hosted.checkReplyWaits(t.Context())
	query := f.provider.comments[0]
	command := reviewprovider.IssueComment{ID: 150, Body: "@coderabbitai rate limit", Author: f.provider.actor,
		CreatedAt: query.CreatedAt.Add(time.Second), UpdatedAt: query.CreatedAt.Add(time.Second)}
	at := query.CreatedAt.Add(2 * time.Second)
	reply := reviewprovider.IssueComment{ID: 101, Body: f.provider.reply, Author: f.provider.bot, CreatedAt: at, UpdatedAt: at}
	f.provider.comments = append(f.provider.comments, command, reply)
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	if state, checks, replacement, _ := replyWaitRow(t, f, op.ID); state != "waiting" || checks != 1 || replacement != "" {
		t.Fatal("unattributable reply drove the wait", state, checks, replacement)
	}
}

type hostedReadFailureFixture struct {
	HostedProvider
	failure error
	reads   int
}

func (p *hostedReadFailureFixture) IssueComments(ctx context.Context, repo string, pull int64) ([]reviewprovider.IssueComment, error) {
	p.reads++
	if p.failure != nil {
		return nil, p.failure
	}
	return p.HostedProvider.IssueComments(ctx, repo, pull)
}

func TestHostedReplyWaitReadFailureKeepsHoldAndHonorsProvenFloor(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	queries := f.provider.queries
	f.hosted.checkReplyWaits(t.Context())
	now := time.Now().UTC()
	floor := now.Add(8 * time.Minute)
	provider := &hostedReadFailureFixture{HostedProvider: f.provider, failure: &reviewprovider.Error{
		Code: "provider_rate_limited", Status: 429,
		RetryTiming: reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: now, NotBefore: floor},
	}}
	f.hosted.provider = provider
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	var due string
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT next_check_at FROM review_hosted_reply_waits WHERE operation_id=?", op.ID).Scan(&due); err != nil || due != floor.Format(time.RFC3339Nano) {
		t.Fatalf("proof floor was not retained exactly: %s %v", due, err)
	}
	f.hosted.checkReplyWaits(t.Context())
	if state, count, replacement, _ := replyWaitRow(t, f, op.ID); state != "waiting" || count != 1 || replacement != "" || provider.reads != 1 || f.provider.queries != queries {
		t.Fatalf("early read/repost or changed wait: state=%s count=%d replacement=%q reads=%d", state, count, replacement, provider.reads)
	}
	// Fixture time advances to due while the original query now has a reply.
	provider.failure = nil
	f.provider.delay = 0
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	if state, _, replacement, _ := replyWaitRow(t, f, op.ID); state != "replied" || replacement == "" || provider.reads != 2 || f.provider.queries != queries {
		t.Fatalf("genuine recovery did not resume original query: %s %q", state, replacement)
	}
}

func TestHostedReplyWaitUnknownAtDeadlineCannotReaskOrUnlockSameHead(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	queries := f.provider.queries
	f.hosted.checkReplyWaits(t.Context())
	p := &hostedReadFailureFixture{HostedProvider: f.provider, failure: errors.New("synthetic comments unavailable")}
	f.hosted.provider = p
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE review_hosted_reply_waits SET deadline_at=? WHERE operation_id=?", time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano), op.ID); err != nil {
		t.Fatal(err)
	}
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	f.hosted.checkReplyWaits(t.Context())
	if state, _, replacement, outcome := replyWaitRow(t, f, op.ID); state != "expired" || outcome != "source_read_failed" || replacement != "" || p.reads != 1 || f.provider.queries != queries {
		t.Fatalf("read error authorized a re-ask or continuing poll: %s %s %q reads=%d", state, outcome, replacement, p.reads)
	}
	scope := f.scope(t, f.writer, false)
	req := reviewexec.Request{ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "hosted", HeadSHA: f.headSHA}
	_, err := f.engine.Enqueue(t.Context(), scope, "before-explicit-abandon", req)
	var refused *core.Error
	if !errors.As(err, &refused) || refused.Code != "hosted_allowance_reply_waiting" || refused.Details.(map[string]string)["reason"] != "source_read_failed" {
		t.Fatalf("expired unknown did not hold same head: %v", err)
	}
	held, err := f.engine.ReadOperation(t.Context(), scope, op.ID)
	if err != nil || held.State != "held" || held.AttemptID == "" {
		t.Fatalf("read failure changed operation/attempt custody: %+v %v", held, err)
	}
	if _, err := f.engine.ControlOperation(t.Context(), scope, "explicit-abandon-unknown", op.ID, reviewexec.OperationControl{ExpectedRevision: held.Revision, Action: "abandon_reply_wait"}); err != nil {
		t.Fatalf("supported explicit abandonment was unreachable: %v", err)
	}
	if state, _, _, outcome := replyWaitRow(t, f, op.ID); state != "abandoned" || outcome != "agent_abandoned" {
		t.Fatalf("abandonment did not retire the exact unknown hold: %s %s", state, outcome)
	}
	if _, err := f.engine.Enqueue(t.Context(), scope, "after-explicit-abandon", req); err != nil {
		t.Fatalf("authorized abandonment did not release same-head guard: %v", err)
	}
}

func TestHostedReplyReadFailureOnlyAcceptsProvenBoundedProviderTiming(t *testing.T) {
	now := time.Now().UTC()
	for _, name := range []string{"ordinary", "unknown", "too_long", "uncertain", "proven"} {
		t.Run(name, func(t *testing.T) {
			p := &reviewprovider.Error{Code: "provider_rate_limited", Status: 403,
				RetryTiming: reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: now, NotBefore: now.Add(time.Hour)}}
			var err error = p
			switch name {
			case "ordinary":
				err = errors.New("ordinary transient error")
			case "unknown":
				p.RetryTiming.State = "unknown"
			case "too_long":
				p.RetryTiming.NotBefore = now.Add(25 * time.Hour)
			case "uncertain":
				p.OutcomeUnknown = true
			}
			got := hostedReplyReadFailure(err)
			if !got.SourceReadFailed || got.Open || got.CurrentHeadSHA != "" || got.Replied ||
				(got.SourceRetryNotBefore.Equal(now.Add(time.Hour)) != (name == "proven")) {
				t.Fatalf("read error supplied unproven facts: %+v", got)
			}
		})
	}
}

func TestHostedReplyWaitCanAbandonBeforeAdoption(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	scope := f.scope(t, f.writer, false)
	held, err := f.engine.ReadOperation(t.Context(), scope, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	queries := f.provider.queries
	if _, err := f.engine.ControlOperation(t.Context(), scope, "abandon-before-adoption", op.ID, reviewexec.OperationControl{ExpectedRevision: held.Revision, Action: "abandon_reply_wait"}); err != nil {
		t.Fatal(err)
	}
	f.hosted.checkReplyWaits(t.Context())
	state, _, replacement, outcome := replyWaitRow(t, f, op.ID)
	if state != "abandoned" || outcome != "agent_abandoned" || replacement != "" || f.provider.queries != queries {
		t.Fatalf("abandoned wait was adopted or re-asked: %s/%s/%s", state, outcome, replacement)
	}
}

func TestHostedReplyWaitRoundRefusalLeavesNoQueuedReplacement(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	f.hosted.checkReplyWaits(t.Context())
	zero := int64(0)
	if _, err := f.engine.ConfigureRoundControl(t.Context(), f.scope(t, f.admin, true), "close-waiting-round", 2, "hosted", reviewexec.RoundControlRequest{ExpectedRevision: &zero, Action: "close"}); err != nil {
		t.Fatal(err)
	}
	queries := f.provider.queries
	f.provider.delay = 0
	makeReplyCheckDue(t, f, op.ID)
	f.hosted.checkReplyWaits(t.Context())
	state, _, replacement, outcome := replyWaitRow(t, f, op.ID)
	var operations int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM review_operations WHERE pull_number=2 AND channel='hosted'`).Scan(&operations); err != nil {
		t.Fatal(err)
	}
	if state != "replied" || outcome != "review_round_closed" || replacement != "" || operations != 1 || f.provider.queries != queries {
		t.Fatalf("ordinary refusal left work or re-asked the provider: %s/%s/%s/%d", state, outcome, replacement, operations)
	}
}

func TestHostedReplyWaitEndsWhenItsCapabilityIsGone(t *testing.T) {
	f := newHostedDriverFixture(t)
	op := holdReplyPending(t, f)
	f.hosted.checkReplyWaits(t.Context())
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_hosted_reply_waits SET capability_fingerprint='retired' WHERE operation_id=?`, op.ID); err != nil {
		t.Fatal(err)
	}
	f.hosted.checkReplyWaits(t.Context())
	if state, _, _, outcome := replyWaitRow(t, f, op.ID); state != "superseded" || outcome != "capability_changed" {
		t.Fatalf("a wait nothing polls still blocks new requests: %s/%s", state, outcome)
	}
}
