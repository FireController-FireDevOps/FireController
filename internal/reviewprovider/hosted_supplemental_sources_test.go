package reviewprovider

import (
	"strings"
	"testing"
	"time"
)

func TestProveHostedSupplementalReviewSourcesKeepsPrimarySeparate(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	actor := Author{ID: 42, Login: "fixture[bot]", Kind: "Bot"}
	primary := HostedReview{ID: 100, HeadSHA: head, Author: actor, State: "commented", SubmittedAt: start.Add(time.Minute)}
	supplement := HostedReview{ID: 101, HeadSHA: head, Author: actor, State: "commented", SubmittedAt: start.Add(2 * time.Minute),
		Body: hostedScopeDeclaration(base, head) + "\nAn ordinary additional review note."}
	publication := HostedPublication{
		State: "attributed", PublicationID: "published", ProviderAttemptID: "attempt",
		Trigger: HostedTriggerRecovery{State: "adopted", CreatedAt: start},
		Batches: []HostedReview{primary}, EligibleReviews: []HostedReview{primary, supplement},
	}
	inventory := HostedFindingInventory{Complete: true, Publication: publication}
	findings := []HostedFinding{{ReviewID: 100, Kind: "inline"}, {ReviewID: 101, Kind: "outside_diff"}}
	proofs, ok := ProveHostedSupplementalReviewSources(inventory, head, base, findings)
	if !ok || len(proofs) != 1 || proofs[0].ReviewID != 101 || proofs[0].HeadSHA != head ||
		proofs[0].BaseSHA != base || proofs[0].ActorID != actor.ID || len(inventory.Publication.Batches) != 1 {
		t.Fatal("exact proof or primary identity lost", proofs, ok)
	}

	inventory.Publication.EligibleReviews = []HostedReview{primary}
	if proofs, ok := ProveHostedSupplementalReviewSources(inventory, head, base, findings); ok || len(proofs) != 0 {
		t.Fatal("missing supplemental source unexpectedly proved")
	}
}
