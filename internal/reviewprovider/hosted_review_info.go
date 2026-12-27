package reviewprovider

import (
	"regexp"
	"strings"
	"time"
)

// HostedArchitectureSummary supplies the PR-level rows for a marked review
// whose own body contains only Review info. The publication marker stays
// authoritative for identity, the standing comment for the finding text.
type HostedArchitectureSummary struct {
	Summary       IssueComment
	ProviderRunID string
	Architecture  []ArchitectureFinding
}

var securityPass = regexp.MustCompile(`^<!-- final_review_security_pass:(` + publicationUUID + `):` + publicationUUID + `:(minimal|low|moderate|high|critical) -->$`)

// A mutable comment can cover a different head, an older run on the same
// head, or a later request. Require a single settled update in this window,
// with the exact reviewed head and the run named by the submitted review.
// Missing or unreadable rows never prove a clean review.
func reviewInfoArchitecture(snapshot HostedPublicationSnapshot, review HostedReview, provider Author, run string, closing time.Time) *HostedArchitectureSummary {
	var result *HostedArchitectureSummary
	for _, c := range snapshot.IssueComments {
		if !publicationActor(c.Author, provider) || c.UpdatedAt.Before(review.SubmittedAt) || !closing.IsZero() && !c.UpdatedAt.Before(closing) {
			continue
		}
		body := strings.ReplaceAll(c.Body, "\r\n", "\n")
		if !strings.HasPrefix(body, "<!-- coderabbit-ai-generated:v1 -->\n\n<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n") {
			continue
		}
		if result != nil || snapshot.ObservedAt.Sub(c.UpdatedAt) < standingSettle || strings.Count(body, "<!-- final_review_risk_coverage:") != 1 || strings.Count(body, "<!-- final_review_security_pass:") != 1 {
			return nil
		}
		_, line, _, valid := standingSections(body, nil, false)
		coverage := standingCoverage.FindStringSubmatch(line)
		if !valid || coverage == nil || coverage[1] != review.HeadSHA || coverage[2] != review.HeadSHA || coverage[3] != "" {
			return nil
		}
		_, after, _ := strings.Cut(body, line+"\n")
		next, _, _ := strings.Cut(after, "\n")
		if pass := securityPass.FindStringSubmatch(next); pass == nil || pass[1] != run {
			return nil
		}
		if !strings.Contains(after, "\n<!-- architecture_review_start -->\n") {
			return nil
		}
		items, _, ok := standingArchitecture(body)
		if !ok || len(items) == 0 {
			return nil
		}
		result = &HostedArchitectureSummary{Summary: c, ProviderRunID: run, Architecture: items}
	}
	return result
}
