package gitref

import (
	"strings"
	"testing"
)

func TestValidBranchName(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"develop", true}, {"topic/feature", true}, {" release", false}, {"refs/heads/topic", false},
		{"HEAD", false}, {"topic/HEAD", true}, {"head", true},
		{"topic/branch.lock", false}, {"topic//branch", false}, {"topic/.branch", false},
		{"branch..name", false}, {"branch@{name", false}, {"@", false}, {"-branch", false},
		{"topic\\branch", false}, {"topic\u0007", false}, {"topic\u00a0branch", false},
		{"branch.", false}, {"", false}, {strings.Repeat("x", 200), true}, {strings.Repeat("x", 201), false},
	} {
		if got := ValidBranchName(tc.name); got != tc.want {
			t.Errorf("ValidBranchName(%q)=%t want=%t", tc.name, got, tc.want)
		}
	}
}
