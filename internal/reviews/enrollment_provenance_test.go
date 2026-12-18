package reviews

import (
	"strings"
	"testing"
)

func TestExactEnrollmentFileCountEvidence(t *testing.T) {
	valid := PullInput{State: "open", HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "main", Diff: &PullDiff{Files: 37}}
	if got := enrollmentObservedFileCount(valid); got != 37 {
		t.Fatalf("got %d, want 37", got)
	}
	for name, update := range map[string]func(*PullInput){
		"missing diff":          func(p *PullInput) { p.Diff = nil },
		"unknown size":          func(p *PullInput) { p.Diff = &PullDiff{} },
		"outside default tiers": func(p *PullInput) { p.Diff = &PullDiff{Files: 101} },
		"missing head":          func(p *PullInput) { p.HeadSHA = "" },
		"missing base":          func(p *PullInput) { p.BaseSHA = "" },
		"missing base ref":      func(p *PullInput) { p.BaseRef = "" },
		"closed pull":           func(p *PullInput) { p.State = "closed" },
	} {
		t.Run(name, func(t *testing.T) {
			p := valid
			update(&p)
			if got := enrollmentObservedFileCount(p); got != 0 {
				t.Fatalf("got %d, want 0", got)
			}
		})
	}
}

func TestEnrollmentEventEvidenceIsBounded(t *testing.T) {
	counts := map[int64]int64{}
	retainEnrollmentFileCount(counts, 1, 0)
	if len(counts) != 0 {
		t.Fatal("retained unknown count")
	}
	for i := int64(1); i <= 101; i++ {
		retainEnrollmentFileCount(counts, i, 37)
	}
	if len(counts) != 100 || counts[100] != 37 || counts[101] != 0 {
		t.Fatalf("wrong bounded event counts: %v", counts)
	}
}
