package reviewprovider

import "testing"

func TestHostedComparisonClaimUsesWholeReviewingWord(t *testing.T) {
	if hostedComparisonClaim("Previewing files that changed in this PR is useful.") {
		t.Fatal("ordinary previewing prose was classified as a comparison declaration")
	}
	if !hostedComparisonClaim("Reviewing files that changed in this PR") {
		t.Fatal("ordinary comparison lead was not recognized")
	}
}

func TestCurrentReviewInfoHeadingAtEndOfInput(t *testing.T) {
	for _, lines := range [][]findingLine{nil, {{text: "Ordinary prose"}}, {{text: ""}}} {
		if _, _, ok := currentReviewInfoHeading(lines, len(lines)); ok {
			t.Fatal("end of input was recognized as a heading")
		}
	}
}
