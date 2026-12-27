package reviewprovider

import (
	"strings"
	"testing"
	"time"
)

func reviewInfoFixture(t *testing.T) hfFixture {
	t.Helper()
	f := submittedCurrentFixture(t)
	v := &f.snapshot.Reviews[0]
	_, info, _ := strings.Cut(externalCurrentSubmission(v.HeadSHA, true), "<h6>")
	v.Body = "<!-- coderabbit-ai-generated:v1 -->\n\n<h6>" + info + "\n\n" + publicationTestMarker(1, 1)
	f.snapshot.ReviewComments = []ReviewComment{}
	c := &f.snapshot.IssueComments[1]
	c.CreatedAt = f.snapshot.IssueComments[0].CreatedAt.Add(-time.Hour)
	c.UpdatedAt = v.SubmittedAt.Add(5 * time.Second)
	f.snapshot.ObservedAt = c.UpdatedAt.Add(standingSettle)
	c.Body = strings.NewReplacer("HEAD", v.HeadSHA, "SHORT", v.HeadSHA[:5], "RUN", externalZeroRun).Replace(`<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- final_review_risk_start -->
<!-- final_review_risk_label
**Merge Risk:** **🟡 Moderate** · up to ` + "`" + `SHORT` + "`" + `
-->
<!-- final_review_risk_coverage:{"sourceCommitId":"HEAD","coveredCommitId":"HEAD","kind":"reviewed"} -->
<!-- final_review_security_pass:RUN:12345678-abcd-1234-abcd-123456789abc:moderate -->
<!-- final_review_risk_end -->
<!-- architecture_review_start -->
This update carried forward earlier architecture findings.
**Architecture findings**
- **Minor · reliability · observed:** A slow confirmation delays local cleanup.

<!-- architecture_review_end -->`)
	return f
}

func TestMarkedReviewInfoPreservesStandingFinding(t *testing.T) {
	f := reviewInfoFixture(t)
	got := f.extract(t)
	p := got.Publication
	base := strings.Repeat("b", 40)
	if _, ok := ResolveHostedComparison(p, f.intent.HeadSHA, base, base); !ok || !got.Complete || len(got.Findings) != 1 || p.PublicationID == "" || len(p.Batches) != 1 || !p.FinishedAt.Equal(f.snapshot.IssueComments[1].UpdatedAt) {
		t.Fatal(got.Reason, p.State, len(got.Findings))
	}
	item := got.Findings[0]
	if item.Kind != "architecture" || item.CommentID != 0 || item.ReviewID != f.snapshot.Reviews[0].ID || !strings.Contains(item.Detail, externalZeroRun) || !strings.Contains(item.Detail, "local cleanup") {
		t.Fatal(item)
	}
}

func TestMarkedReviewInfoNeedsAProvenInventory(t *testing.T) {
	for _, mode := range []string{"no summary", "stale", "other head", "other run", "duplicate", "malformed", "no finding", "still settling", "unknown root list", "unbilled", "wrong file count", "extra claim", "reused run", "pending"} {
		t.Run(mode, func(t *testing.T) {
			f := reviewInfoFixture(t)
			v := &f.snapshot.Reviews[0]
			c := &f.snapshot.IssueComments[1]
			switch mode {
			case "no summary":
				f.snapshot.IssueComments = f.snapshot.IssueComments[:1]
			case "stale":
				c.UpdatedAt = v.SubmittedAt.Add(-time.Second)
			case "other head":
				c.Body = strings.Replace(c.Body, v.HeadSHA, strings.Repeat("c", 40), 1)
			case "other run":
				c.Body = strings.Replace(c.Body, externalZeroRun, submittedTestRun, 1)
			case "duplicate":
				extra := *c
				extra.ID += 123
				f.snapshot.IssueComments = append(f.snapshot.IssueComments, extra)
			case "malformed":
				c.Body = strings.Replace(c.Body, "Minor", "?", 1)
			case "no finding":
				c.Body = strings.Split(c.Body, "**Architecture findings**")[0] + "<!-- architecture_review_end -->"
			case "still settling":
				f.snapshot.ObservedAt = f.snapshot.ObservedAt.Add(-time.Second)
			case "unknown root list":
				f.snapshot.ReviewComments = nil
			case "unbilled":
				v.Body = strings.Replace(v.Body, "used your", "did not use your", 1)
			case "wrong file count":
				v.Body = strings.Replace(v.Body, "processing: 2", "processing: 8", 1)
			case "extra claim":
				v.Body = strings.Replace(v.Body, "<h6>", "Unknown finding\n<h6>", 1)
			case "reused run", "pending":
				old := *v
				old.ID += 44
				old.SubmittedAt = f.snapshot.IssueComments[0].CreatedAt.Add(-time.Hour)
				if mode == "pending" {
					old.State = "pending"
					old.SubmittedAt = time.Time{}
				}
				f.snapshot.Reviews = append(f.snapshot.Reviews, old)
			}
			got := f.extract(t)
			if got.Complete {
				t.Fatal("unproven inventory", got.Reason)
			}
			if mode == "no summary" || mode == "malformed" || mode == "no finding" {
				base := strings.Repeat("b", 40)
				if !HostedCheckOnlyFinished(got.Publication, v.HeadSHA, base, base) || HostedCheckOnlyFinished(got.Publication, v.HeadSHA, strings.Repeat("d", 40), strings.Repeat("d", 40)) {
					t.Fatal("lost finished comparison or accepted another one", got.Reason)
				}
			}
		})
	}
}

// A terminal marked batch can contain only metadata, while its paired standing
// summary contains a risk narrative without an explicit finding inventory.
// Matching run and head identify the publication, not the completeness of its
// findings, and a partial security-coverage marker is not a zero verdict.
func TestMarkedReviewInfoRiskNarrativeWithoutInventoryStaysUnproven(t *testing.T) {
	f := reviewInfoFixture(t)
	v := &f.snapshot.Reviews[0]
	c := &f.snapshot.IssueComments[1]
	c.Body = strings.NewReplacer("HEAD", v.HeadSHA, "SHORT", v.HeadSHA[:5], "RUN", externalZeroRun, "TICK", "\x60").Replace(`<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- final_review_risk_start -->
<!-- final_review_risk_label
**Merge Risk:** **🔵 Low** · up to TICKSHORTTICK
-->
<!-- final_review_risk_coverage:{"sourceCommitId":"HEAD","coveredCommitId":"HEAD","kind":"reviewed"} -->
<!-- final_review_security_pass:RUN:12345678-abcd-1234-abcd-123456789abc:minimal -->

The documentation changes are bounded. The remaining concern is whether the new review skill is available; confirm it as a follow-up.

<!-- final_review_risk_target https://app.coderabbit.ai/change-stack/owner/repo/pull/7/commits/HEAD/runs/RUN/overview?cs_focus=merge-risk -->
<!-- final_review_risk_end -->
<details>
<summary><strong>Security architecture risk:</strong> <strong><picture><img src="https://example.test/risk.svg" width="16" height="16" align="absmiddle" alt=""></picture> Minimal</strong> · up to <code>SHORT</code></summary>
<dl>
<dd>
<br>

<!-- architecture_review_start -->
<!-- architecture_review_label
### Security Architecture Review

**Security architecture risk:** **⚪ Minimal** · up to TICKSHORTTICK
-->

<details>
<summary><strong>Security review details</strong></summary>
<dl>
<dd>
<br>

**Security Blast Radius**
- _observed_ — Documentation only.

**Trust Boundaries and Controls**
- _observed_ — No changed runtime control.

</dd>
</dl>
</details>
<!-- security_architecture_risks new=0 open=0 worst=none partial=1 -->
<!-- architecture_review_end -->

</dd>
</dl>
</details>`)
	base := strings.Repeat("b", 40)
	for name, extract := range map[string]func(HostedPublicationSnapshot, HostedTriggerIntent, Author, Author, time.Time) (HostedFindingInventory, error){
		"strict":  ExtractHostedFindings,
		"lenient": ExtractHostedFindingsLenient,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := extract(f.snapshot, f.intent, f.poster, f.bot, f.earliest)
			if err != nil || got.Complete || got.Reason != "hosted_finished_inventory_unproven" ||
				got.Publication.ReviewInfoSummary != nil || len(got.Findings) != 0 ||
				got.Publication.StandingZero != nil {
				t.Fatal("risk narrative manufactured finding inventory or credit", got, err)
			}
			p := got.Publication
			if !HostedCheckOnlyFinished(p, v.HeadSHA, base, base) ||
				HostedCheckOnlyFinished(p, v.HeadSHA, strings.Repeat("d", 40), strings.Repeat("d", 40)) {
				t.Fatal("lost terminal comparison evidence or accepted another base", got.Reason)
			}
		})
	}
}

func TestMarkedReviewInfoWithOldAnnotation(t *testing.T) {
	f := reviewInfoFixture(t)
	old, baseline, _, _, _, _ := annotationBaselineFixture(t)
	trigger := f.snapshot.IssueComments[0].CreatedAt
	root := &baseline.ReviewComments[0]
	root.Author = f.bot
	root.CreatedAt = trigger.Add(-time.Hour)
	root.UpdatedAt = trigger.Add(-time.Minute)
	baseline.ObservedAt = trigger.Add(-time.Second)
	baseline.Reviews[0].Author = f.bot
	baseline.Reviews[0].SubmittedAt = root.CreatedAt
	f.snapshot.Reviews = append(f.snapshot.Reviews, baseline.Reviews...)
	old.ReviewComments[0] = *root
	old.ReviewComments[0].Body += "\n\n✅ Addressed in commit " + f.intent.HeadSHA[:7]
	old.ReviewComments[0].UpdatedAt = trigger.Add(time.Second)
	f.snapshot.ReviewComments = old.ReviewComments
	extract := func() HostedFindingInventory {
		t.Helper()
		got, err := ExtractHostedFindingsWithBaseline(f.snapshot, baseline, f.intent, f.poster, f.bot, f.earliest)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := extract(); !got.Complete || len(got.Findings) != 1 {
		t.Fatal(got.Reason)
	}
	f.snapshot.IssueComments = f.snapshot.IssueComments[:1]
	base := strings.Repeat("b", 40)
	if got := extract(); got.Complete || !HostedCheckOnlyFinished(got.Publication, f.intent.HeadSHA, base, base) {
		t.Fatal(got.Reason)
	}
	f.snapshot.ReviewComments[0].UpdatedAt = f.snapshot.Reviews[0].SubmittedAt.Add(time.Second)
	if got := extract(); got.Complete || HostedCheckOnlyFinished(got.Publication, f.intent.HeadSHA, base, base) {
		t.Fatal("omitted a later edit")
	}
}

func TestMarkedReviewInfoVisibleArchitectureList(t *testing.T) {
	const start = "<!-- architecture_review_start -->"
	const heading = "**Architecture findings**"
	const end = "<!-- architecture_review_end -->"
	const another = "- **Major · security · observed:** A second concern."
	for _, mode := range []string{"spaced", "unreadable", "fenced section", "fenced list", "quoted", "hidden", "preformatted"} {
		t.Run(mode, func(t *testing.T) {
			f := reviewInfoFixture(t)
			body := &f.snapshot.IssueComments[1].Body
			wrap := func(marker, open, close string) {
				*body = strings.Replace(*body, marker, open+"\n"+marker, 1)
				*body = strings.Replace(*body, end, end+"\n"+close, 1)
			}
			switch mode {
			case "spaced":
				*body = strings.Replace(*body, end, another+"\n\n"+end, 1)
			case "unreadable":
				*body = strings.Replace(*body, end, "- **Unrecognized:** Another concern.\n"+end, 1)
			case "fenced section":
				wrap(start, "~~~md", "~~~")
			case "fenced list":
				wrap(heading, "```", "```")
			case "quoted":
				*body = strings.Replace(*body, heading, "> "+heading, 1)
			case "hidden":
				*body = strings.Replace(*body, heading, "<!--\n"+heading+"\n-->", 1)
			case "preformatted":
				wrap(start, "<pre>", "</pre>")
			}
			got := f.extract(t)
			if mode == "spaced" {
				if !got.Complete || len(got.Findings) != 2 || !strings.Contains(got.Findings[1].Detail, "second concern") {
					t.Fatal("missing spaced bullet", got.Reason, len(got.Findings))
				}
			} else if got.Complete {
				t.Fatal("accepted an unreadable list or example")
			}
		})
	}
}
