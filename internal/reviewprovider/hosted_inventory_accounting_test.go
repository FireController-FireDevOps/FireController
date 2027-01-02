package reviewprovider

import "testing"

func TestBatchFindingCountKeepsStandingArchitectureSeparate(t *testing.T) {
	item := ArchitectureFinding{Severity: "Minor", Text: "An ordinary architecture observation."}
	publication := HostedPublication{
		Batches: []HostedReview{{ID: 12, Body: "Ordinary batch description."}},
		ReviewInfoSummary: &HostedArchitectureSummary{
			Architecture: []ArchitectureFinding{item},
		},
	}
	inventory := HostedFindingInventory{
		Publication: publication,
		Findings: []HostedFinding{
			{ReviewID: 12, Kind: architectureFindingKind, Fingerprint: architectureFingerprint(item)},
			{ReviewID: 12, CommentID: 13, Kind: "inline"},
		},
	}
	d := findingDecoder{inventory: &inventory}
	if got := d.batchFindings(publication); got != 1 {
		t.Fatalf("standing architecture counted as a batch item: %d", got)
	}
	if len(inventory.Findings) != 2 {
		t.Fatal("accounting removed an actual retained finding")
	}
}

func TestWithholdUnreadEmptyInventoryKeepsWarningsAndReadFindings(t *testing.T) {
	for _, tc := range []struct {
		name     string
		findings []HostedFinding
		warnings []string
		want     bool
	}{
		{"ordinary zero", nil, nil, true},
		{"unread zero", nil, []string{HostedFindingsMissing}, false},
		{"partly read", []HostedFinding{{Title: "A read finding."}}, []string{HostedFindingsMissing}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inventory := HostedFindingInventory{
				Complete: true, Reason: "finding_inventory_complete",
				Findings: tc.findings, CoverageLimits: tc.warnings,
			}
			withholdUnreadEmptyInventory(&inventory)
			if inventory.Complete != tc.want || len(inventory.Findings) != len(tc.findings) ||
				len(inventory.CoverageLimits) != len(tc.warnings) {
				t.Fatal("incorrect inventory disposition", inventory)
			}
			if !tc.want && inventory.Reason != "finding_inventory_incomplete" {
				t.Fatal("unread inventory did not retain a hold reason")
			}
		})
	}
}
