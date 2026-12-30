package reviewruntime

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestReviewInfoKeepsBothSourcesForDecision(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, r := runtimeStandingFixture(t, func(b *HostedCaptureRecord) { time.Sleep(time.Until(b.FinishedAt)) }, nil)
		head := r.Intent.HeadSHA
		v := reviewprovider.HostedReview{ID: 200, HeadSHA: head, State: "commented", Author: r.ProviderActor, SubmittedAt: r.EarliestPosting.Add(time.Second)}
		r.Snapshot.Reviews = []reviewprovider.HostedReview{v}
		r = submittedReviewRecord(r, f.f.baseSHA)
		r.Snapshot.IssueComments = r.Snapshot.IssueComments[:2]
		body := r.Snapshot.Reviews[0].Body
		body = strings.Replace(body, "**Actionable comments posted: 1**\n\n---", "<h6>", 1)
		body = strings.Replace(body, "</details>\n</details>\n<!--", "</details>\n**Included review availability:** This review used your included allowance. Your plan provides up to 1 included review per hour; 0 remain after this review.\n</details>\n</h6>\n<!--", 1)
		r.Snapshot.Reviews[0].Body = body + "\n" + hostedRetainPublicationMarker()
		c := &r.Snapshot.IssueComments[1]
		c.UpdatedAt = v.SubmittedAt.Add(5 * time.Second)
		r.Snapshot.ObservedAt = c.UpdatedAt.Add(3 * time.Minute)
		r.FinishedAt = r.Snapshot.ObservedAt
		time.Sleep(time.Until(r.FinishedAt))
		c.Body = strings.NewReplacer("HEAD", head, "SHORT", head[:5]).Replace(`<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- final_review_risk_start -->
<!-- final_review_risk_label
**Merge Risk:** **🟡 Moderate** · up to ` + "`" + `SHORT` + "`" + `
-->
<!-- final_review_risk_coverage:{"sourceCommitId":"HEAD","coveredCommitId":"HEAD","kind":"reviewed"} -->
<!-- final_review_security_pass:33333333-3333-4333-8333-333333333333:12345678-abcd-1234-abcd-123456789abc:moderate -->
<!-- final_review_risk_end -->
<!-- architecture_review_start -->
**Architecture findings**
- **Minor · reliability · observed:** The cleanup takes too long.

<!-- architecture_review_end -->`)
		result, err := RetainHosted(t.Context(), f.captures, f.f.engine, f.a, r)
		if err != nil || !result.Complete {
			t.Fatal(result.Reason, err)
		}
		evidence, err := f.f.engine.ReadReviewEvidence(t.Context(), f.f.scopeWithAccess(t, f.f.reader, false, "read"), result.Receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		in := evidence.Capture
		h := in.Hosted
		if h == nil || h.PublicationID == "" || h.ProviderAttemptID == "" || len(h.ReviewIDs) != 1 || h.ReviewIDs[0] != v.ID || h.StandingSummary != nil || len(h.Sources) != 1 || h.Sources[0].ReviewID != v.ID || h.Sources[0].CommentID != 0 || h.Sources[0].Kind != "architecture" || len(in.Review.Findings) != 1 || !strings.Contains(in.Review.Findings[0].Detail, "standing comment 501 updated") {
			t.Fatal("missing publication or standing finding", h)
		}
		if err = reviewexec.ValidateRetainedReviewCapture(in); err != nil {
			t.Fatal(err)
		}
		if _, err = f.f.engine.Advance(t.Context(), f.f.project, f.a.ID, f.a.Revision, "completed", "synthetic_complete", f.a.ExternalID); err != nil {
			t.Fatal(err)
		}
		adjudication, err := f.f.engine.ReadReviewAdjudication(t.Context(), f.f.scope(t, f.f.writer, false), result.Receipt.ID)
		if err != nil || adjudication.Finalized {
			t.Fatal("finding must await a decision", err)
		}
		h.ProviderAttemptID = ""
		if reviewexec.ValidateRetainedReviewCapture(in) == nil {
			t.Fatal("accepted missing publication attempt")
		}
	})
}

func TestFinishedHostedResultDoesNotShowAnEarlierRunningCheck(t *testing.T) {
	f, captures, a, base := recoveryRuntimeFixture(t, "active")
	recoveryRuntimeMetadata(t, f, a)
	base.record.Snapshot.Reviews = []reviewprovider.HostedReview{}
	base.record.Snapshot.ReviewComments = []reviewprovider.ReviewComment{}
	reader := &hostedSupersedeReader{hostedRecoveryReader: base, check: "running", pull: reviewprovider.Pull{Number: 2, State: "open", HeadSHA: a.Anchor.CandidateSHA}}
	run := func(want string) {
		t.Helper()
		result, err := RecoverHosted(t.Context(), reader, captures, f.engine, f.project, a.ID, "runtime-capability", base.record.PostingActor, base.record.ProviderActor)
		if err != nil || result.State != want {
			t.Fatal(result, err)
		}
	}
	run("active")
	proof, err := f.engine.ReadHostedAttemptActivity(t.Context(), f.project, a)
	if err != nil || proof == nil || proof.CheckRunID != 174 {
		t.Fatal(proof, err)
	}
	unsupportedFinishedSnapshot(&reader.record.Snapshot, reader.record.ProviderActor, 100)
	run("uncertain")
	status, err := f.engine.ReadOperationStatus(t.Context(), f.scope(t, f.writer, false), a.OperationID)
	if err != nil || status.Stage != "capture_blocked" || status.Observer == nil || status.Observer.Activity != "" {
		t.Fatal(status.Stage, status.Observer, err)
	}
}
