package reviewruntime

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func hostedRetainGroupedArchitecture() string {
	return `<!-- actionable-findings-layout:v1 -->

#### Architecture Findings

<dl><dd>

<details>
<summary>&nbsp;&nbsp;<sub><picture><img alt="Minor" /></picture></sub> · Keep receipt ordering explicit</summary>

<dl><dd>

<!-- actionable-architecture-row:start -->

<!-- severity:minor -->

<div>Keep receipt ordering explicit in this compatibility note.</div>

<!-- actionable-architecture-row:end -->

</dd></dl>
</details>

</dd></dl>
`
}

func TestRetainHostedOptionalArchitectureKeepsPrimary(t *testing.T) {
	for _, mode := range []string{"same comparison", "different comparison", "comparison not declared", "quoted architecture", "foreign reviewer", "ledger-incompatible title", "long title"} {
		t.Run(mode, func(t *testing.T) {
			f, captures, attempt, record := hostedRetainFixture(t, false)
			primary := record.Snapshot.Reviews[0]
			contributor := primary
			contributor.ID = primary.ID + 1
			contributor.SubmittedAt = primary.SubmittedAt.Add(time.Second)
			section := hostedRetainGroupedArchitecture()
			base := attempt.Anchor.ParentSHA
			switch mode {
			case "different comparison":
				base = strings.Repeat("3", 40)
			case "quoted architecture":
				section = "> " + strings.ReplaceAll(strings.TrimSpace(section), "\n", "\n> ") + "\n"
			case "foreign reviewer":
				contributor.Author.ID++
			case "ledger-incompatible title":
				section = strings.Replace(section, "Keep receipt ordering explicit in this", "Keep receipt ordering\u0085explicit in this", 1)
			case "long title":
				section = strings.Replace(section, "<div>Keep", "<div>"+strings.Repeat("記", 180)+" Keep", 1)
			}
			contributor.Body = section
			if mode != "comparison not declared" {
				contributor.Body = hostedRetainScope(base, attempt.Anchor.CandidateSHA) + "\n\n" + section
			}
			record.Snapshot.Reviews = append(record.Snapshot.Reviews, contributor)
			result, err := RetainHosted(t.Context(), captures, f.engine, attempt, record)
			if err != nil || !result.Complete {
				t.Fatalf("primary no longer completes: %s %v", result.Reason, err)
			}
			evidence, err := f.engine.ReadReviewEvidence(t.Context(), f.scopeWithAccess(t, f.reader, false, "read"), result.Receipt.ID)
			if err != nil {
				t.Fatal(err)
			}
			c := evidence.Capture
			if c.Hosted == nil || c.Hosted.ObservedBaseSHA != attempt.Anchor.ParentSHA || c.Hosted.TriggerCommentID != 100 ||
				c.Hosted.PublicationID != "11111111-1111-1111-1111-111111111111" ||
				c.Hosted.ProviderAttemptID != "22222222-2222-2222-2222-222222222222" ||
				len(c.Review.Findings) == 0 || c.Review.Findings[0].Title != "Preserve exact evidence." {
				t.Fatal("primary proof and finding changed")
			}
			if mode != "same comparison" && mode != "long title" {
				if !reflect.DeepEqual(c.Hosted.ReviewIDs, []int64{primary.ID}) || len(c.Hosted.SupplementalReviews) != 0 || len(c.Review.Findings) != 1 ||
					c.FinishedAt != primary.SubmittedAt.Format(time.RFC3339Nano) {
					t.Fatalf("unsupported supplemental row changed primary: %+v", c.Hosted)
				}
				return
			}
			if !reflect.DeepEqual(c.Hosted.ReviewIDs, []int64{primary.ID}) || len(c.Hosted.SupplementalReviews) != 1 ||
				c.Hosted.SupplementalReviews[0].ReviewID != contributor.ID || c.Hosted.SupplementalReviews[0].HeadSHA != attempt.Anchor.CandidateSHA ||
				c.Hosted.SupplementalReviews[0].BaseSHA != attempt.Anchor.ParentSHA || len(c.Review.Findings) != 2 ||
				c.Review.ReportedFindings != 2 || len(c.Hosted.Sources) != 2 ||
				c.Hosted.Sources[1].Kind != "architecture" || c.Hosted.Sources[1].ReviewID != contributor.ID ||
				c.Review.Findings[1].Path != "" || !strings.Contains(c.Review.Findings[1].Detail, "receipt ordering") ||
				c.FinishedAt != contributor.SubmittedAt.Format(time.RFC3339Nano) {
				t.Fatalf("expected exact optional architecture finding and retained identity: %+v", c.Hosted)
			}
		})
	}
}
