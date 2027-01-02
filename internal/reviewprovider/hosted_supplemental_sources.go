package reviewprovider

import (
	"sort"
	"strings"
	"time"
)

// HostedSupplementalReviewProof is evidence about a non-batch review in an
// already resolved native publication. It never establishes publication or
// comparison authority for primary batches.
type HostedSupplementalReviewProof struct {
	ReviewID    int64
	HeadSHA     string
	BaseSHA     string
	SubmittedAt time.Time
	ActorID     int64
	ActorKind   string
}

// ProveHostedSupplementalReviewSources associates every non-batch finding with
// its independently proven review. The primary publication and its exact
// comparison must already have been resolved by the caller. A source that
// cannot be proved leaves the whole requested association unknown.
func ProveHostedSupplementalReviewSources(inventory HostedFindingInventory, head, base string, findings []HostedFinding) ([]HostedSupplementalReviewProof, bool) {
	p := inventory.Publication
	primary := make(map[int64]bool, len(p.Batches))
	for _, batch := range p.Batches {
		primary[batch.ID] = true
	}
	required := map[int64]bool{}
	for _, finding := range findings {
		if primary[finding.ReviewID] || p.StandingZero != nil && finding.ReviewID == 0 {
			continue
		}
		if finding.ReviewID <= 0 || finding.CommentID != 0 ||
			(finding.Kind != architectureFindingKind && finding.Kind != "outside_diff") {
			return nil, false
		}
		required[finding.ReviewID] = true
	}
	if len(required) == 0 {
		return nil, true
	}
	if !inventory.Complete || p.State != "attributed" || p.Trigger.State != "adopted" ||
		p.Trigger.CreatedAt.IsZero() || p.PublicationID == "" || p.ProviderAttemptID == "" ||
		p.StandingZero != nil || p.SubmittedReview != nil || p.lenient || p.preMergeReviewed ||
		len(p.Batches) == 0 || len(primary) != len(p.Batches) || len(primary)+len(required) > 200 ||
		!validSHA(head) || !validSHA(base) || strings.ToLower(head) != head || strings.ToLower(base) != base {
		return nil, false
	}
	actor := p.Batches[0].Author
	for _, batch := range p.Batches {
		if batch.ID <= 0 || batch.HeadSHA != head || !publicationValidActor(actor) || !publicationActor(batch.Author, actor) {
			return nil, false
		}
	}
	proofs := make([]HostedSupplementalReviewProof, 0, len(required))
	seen := map[int64]bool{}
	for _, review := range p.EligibleReviews {
		if !required[review.ID] {
			continue
		}
		if seen[review.ID] || !publicationActor(review.Author, actor) || review.HeadSHA != head ||
			!review.SubmittedAt.After(p.Trigger.CreatedAt) || !validBody(review.Body) ||
			(review.State != "commented" && review.State != "approved" && review.State != "changes_requested") {
			return nil, false
		}
		scanner := hostedComparisonScanner{head: head, parent: base, merge: base}
		if !scanner.body(review.Body) || scanner.base != base {
			return nil, false
		}
		seen[review.ID] = true
		proofs = append(proofs, HostedSupplementalReviewProof{
			ReviewID: review.ID, HeadSHA: head, BaseSHA: base, SubmittedAt: review.SubmittedAt,
			ActorID: review.Author.ID, ActorKind: review.Author.Kind,
		})
	}
	if len(proofs) != len(required) {
		return nil, false
	}
	sort.Slice(proofs, func(i, j int) bool { return proofs[i].ReviewID < proofs[j].ReviewID })
	return proofs, true
}
