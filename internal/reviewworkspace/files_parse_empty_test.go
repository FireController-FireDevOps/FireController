package reviewworkspace

import (
	"errors"
	"slices"
	"testing"
)

func TestParseChangedPathsRejectsEmptyNameInsideCompleteList(t *testing.T) {
	want := []string{"base-only.txt", "source.txt"}
	valid := []byte("source.txt\x00base-only.txt\x00")
	if got, err := parseChangedPaths(valid); err != nil || !slices.Equal(got, want) {
		t.Fatalf("complete fixture did not parse: %q, %v", got, err)
	}
	invalid := []byte("source.txt\x00\x00base-only.txt\x00")
	if got, err := parseChangedPaths(invalid); !errors.Is(err, errVerification) || got != nil {
		t.Fatalf("empty filename was not rejected without partial paths: %q, %v", got, err)
	}
}
