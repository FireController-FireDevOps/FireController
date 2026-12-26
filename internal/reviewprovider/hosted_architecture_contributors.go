package reviewprovider

import (
	"strings"
	"time"
)

// HostedArchitectureContributions contains only optional rows from extra
// provider reviews. It never supplies comparison proof or selects a batch.
type HostedArchitectureContributions struct {
	Findings   []HostedFinding
	ReviewIDs  []int64
	FinishedAt time.Time
}

// SameComparisonHostedArchitecture inspects only reviews in the provider/head
// window already resolved by the primary publication. A contributor must
// also declare this exact visible comparison and a top-level grouped heading.
func SameComparisonHostedArchitecture(inventory HostedFindingInventory, head, base string) HostedArchitectureContributions {
	p := inventory.Publication
	out := HostedArchitectureContributions{FinishedAt: p.FinishedAt}
	if !inventory.Complete || p.State != "attributed" || p.Trigger.State != "adopted" ||
		p.PublicationID == "" || p.ProviderAttemptID == "" || p.StandingZero != nil || p.SubmittedReview != nil ||
		p.lenient || p.preMergeReviewed || !validSHA(head) || !validSHA(base) {
		return out
	}
	seenIDs := make(map[int64]bool, len(p.Batches))
	for _, batch := range p.Batches {
		seenIDs[batch.ID] = true
	}
	seen := make(map[string]bool, len(inventory.Findings))
	for _, finding := range inventory.Findings {
		seen[finding.Fingerprint] = true
	}
	for _, review := range p.EligibleReviews {
		if review.ID <= 0 || seenIDs[review.ID] || review.HeadSHA != head ||
			!review.SubmittedAt.After(p.Trigger.CreatedAt) || !validBody(review.Body) {
			continue
		}
		if len(seenIDs) >= 200 || len(inventory.Findings)+len(out.Findings) >= 100 {
			break
		}
		scanner := hostedComparisonScanner{head: head, parent: base, merge: base}
		if !scanner.body(review.Body) || scanner.base != base || !visibleGroupedArchitectureContributor(review.Body, head, base) {
			continue
		}
		rows, ok := architectureRows(review.Body)
		if !ok || len(rows) == 0 {
			continue
		}
		// Decode this entire supplemental review independently. Neither an
		// unsupported row nor a size limit can invalidate the primary.
		result := HostedFindingInventory{Complete: true}
		candidateSeen := make(map[string]bool, len(seen))
		for fingerprint := range seen {
			candidateSeen[fingerprint] = true
		}
		decoder := findingDecoder{inventory: &result, seen: candidateSeen}
		for _, row := range rows {
			decoder.recordArchitecture(row, review.ID, 0)
		}
		if !result.Complete || len(result.Findings) == 0 || len(inventory.Findings)+len(out.Findings)+len(result.Findings) > 100 {
			continue
		}
		seen = candidateSeen
		seenIDs[review.ID] = true
		out.ReviewIDs = append(out.ReviewIDs, review.ID)
		out.Findings = append(out.Findings, result.Findings...)
		if review.SubmittedAt.After(out.FinishedAt) {
			out.FinishedAt = review.SubmittedAt
		}
	}
	return out
}

func visibleGroupedArchitectureContributor(body, head, base string) bool {
	if !strings.Contains(body, groupedArchitectureHeading) {
		return false
	}
	lines, sound := findingLines(body)
	if !sound {
		return false
	}
	for _, line := range lines {
		if line.text == groupedArchitectureHeading && !line.hidden && !line.code && line.quote == 0 {
			// Reuse the structure scanner to require a closed prefix. The
			// grouped decoder separately rejects duplicate headings and rows.
			prefix := hostedComparisonScanner{head: head, parent: base, merge: base}
			return prefix.body(body[:line.start])
		}
	}
	return false
}
