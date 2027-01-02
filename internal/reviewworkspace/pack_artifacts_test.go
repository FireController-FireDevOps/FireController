package reviewworkspace

import (
	"slices"
	"strings"
	"testing"
)

func TestNewPackArtifactNamesPreserveExistingAndUnrelatedFiles(t *testing.T) {
	oldKeep := "pack-" + strings.Repeat("a", 40) + ".keep"
	newKeep := "pack-" + strings.Repeat("b", 40) + ".keep"
	before := map[string]struct{}{oldKeep: {}, "tmp_pack_old": {}}
	after := []string{oldKeep, newKeep, "tmp_pack_old", "tmp_pack_new",
		"tmp_other", "pack-" + strings.Repeat("b", 40) + ".pack",
		"pack-not-a-sha.keep", "other.keep"}
	for _, match := range []func(string) bool{isFetchKeep, isRepackTemporary} {
		if got := newPackArtifactNames(before, after, fetchProcessReceipt{}, match); len(got) != 0 {
			t.Fatal("unknown receipt selected artifacts", got)
		}
	}
	confirmed := fetchProcessReceipt{absent: true}
	if got := newPackArtifactNames(before, after, confirmed, isFetchKeep); !slices.Equal(got, []string{newKeep}) {
		t.Fatal("unexpected fetch artifacts", got)
	}
	if got := newPackArtifactNames(before, after, confirmed, isRepackTemporary); !slices.Equal(got, []string{"tmp_pack_new"}) {
		t.Fatal("unexpected repack artifacts", got)
	}
}

func TestFetchProcessReceiptFollowsCleanupAndPreservesUnknown(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		var steps []string
		var receipt fetchProcessReceipt
		finishFetchProcess(func() { steps = append(steps, "cleanup") },
			func() bool {
				steps = append(steps, "confirm")
				return confirmed
			}, &receipt, true)
		if !slices.Equal(steps, []string{"cleanup", "confirm"}) || receipt.absent != confirmed {
			t.Fatalf("unexpected receipt order or value: %v, %v", steps, receipt)
		}
	}
	for _, failed := range []bool{false, true} {
		var receipt *fetchProcessReceipt
		if !failed {
			receipt = &fetchProcessReceipt{absent: true}
		}
		finishFetchProcess(func() {}, func() bool {
			t.Fatal("unrequested receipt performed a confirmation")
			return false
		}, receipt, failed)
		if receipt != nil && receipt.absent {
			t.Fatal("successful command retained an old receipt")
		}
	}
}
