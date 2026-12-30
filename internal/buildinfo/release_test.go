package buildinfo

import (
	"strings"
	"testing"
)

func TestReleaseUsesOnlyAKnownCommit(t *testing.T) {
	built, named, bad := strings.Repeat("a", 40), strings.Repeat("b", 40), "not a commit"
	for _, test := range []struct {
		revision, state string
		named           *string
		commit          string
		modified        bool
	}{
		{"unknown", "unknown", nil, "", false},
		{"unknown", "unknown", &bad, "", false},
		{"unknown", "unknown", &named, named, false},
		{built, "clean", &named, built, false},
		{built, "modified", &named, built, true},
		{built, "unknown", nil, built, true},
	} {
		if commit, modified := release(test.revision, test.state, test.named); commit != test.commit || modified != test.modified {
			t.Errorf("%+v: got %q modified=%v", test, commit, modified)
		}
	}
}
