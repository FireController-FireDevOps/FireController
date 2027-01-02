package reviewexec

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestExternalCapturedIdentityKeepsSupplementalSourcesOutOfPrimaryIdentity(t *testing.T) {
	head := strings.Repeat("a", 40)
	h := &HostedEvidenceMetadata{
		PublicationID: "publication", ProviderAttemptID: "attempt", ReviewIDs: []int64{201},
		SupplementalReviews: []HostedSupplementalReviewMetadata{{ReviewID: 202}},
	}
	captures := []externalNativeCapture{{head: head, hosted: h}}
	run := reviewprovider.ExternalHostedRun{
		HeadSHA: head, ReviewIDs: []int64{201},
		Inventory: reviewprovider.HostedFindingInventory{Publication: reviewprovider.HostedPublication{PublicationID: "publication", ProviderAttemptID: "attempt"}},
	}
	if owned, held := externalCapturedIdentity(captures, run); !owned || held {
		t.Fatal("exact primary identity was not retained")
	}
	run.ReviewIDs = []int64{201, 202}
	if owned, held := externalCapturedIdentity(captures, run); owned || !held {
		t.Fatal("different primary identity did not hold")
	}
	run.ReviewIDs = []int64{202}
	run.Inventory.Publication.PublicationID = "other"
	if owned, held := externalCapturedIdentity(captures, run); owned || !held {
		t.Fatal("supplemental source overlap did not hold")
	}
}
