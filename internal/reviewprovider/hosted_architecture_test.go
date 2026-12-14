package reviewprovider

import (
	"strings"
	"testing"
)

const architectureFixtureBadge = `<sub><picture><source media="(prefers-color-scheme: dark)" srcset="https://example.invalid/minor-dark.svg" /><source media="(prefers-color-scheme: light)" srcset="https://example.invalid/minor.svg" /><img width="72" height="16" alt="Minor" src="https://example.invalid/minor.svg" /></picture></sub> Give the settings example a clearer title`

func TestHostedArchitectureBodyFindingIsRetained(t *testing.T) {
	body := strings.Join([]string{"### Architecture review (1)", architectureStart, architectureFixtureBadge, architectureEnd}, "\n")
	review := HostedReview{ID: 7, Body: body}
	p := HostedPublication{State: "attributed", Batches: []HostedReview{review}, EligibleReviews: []HostedReview{review}}
	if !publicationSummaryOnly(p) {
		t.Fatal("validated rootless inventory was refused")
	}
	got := decodeHostedFindings(p)
	if !got.Complete || len(got.Findings) != 1 {
		t.Fatalf("incomplete: %+v", got)
	}
	f := got.Findings[0]
	if f.Kind != "architecture" || f.Path != "" || f.StartLine != nil || f.EndLine != nil || f.CommentID != 0 || f.ReviewID != 7 || f.Severity != "low" || f.SourceKey != "hosted-review:7:architecture:"+f.Fingerprint {
		t.Fatalf("wrong source: %+v", f)
	}
	for _, invalid := range []string{
		strings.Replace(body, "review (1)", "review (2)", 1),
		strings.Replace(body, architectureEnd, "", 1),
		strings.Replace(body, `alt="Minor"`, `alt="Unknown"`, 1),
		"~~~\n" + body + "\n~~~",
		body + "\nUnexpected unknown layout",
	} {
		review.Body = invalid
		p.Batches[0], p.EligibleReviews[0] = review, review
		if publicationSummaryOnly(p) {
			t.Fatal("unproven summary-only inventory passed")
		}
	}
}
