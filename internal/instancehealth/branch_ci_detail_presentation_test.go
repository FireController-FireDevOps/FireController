package instancehealth

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBranchDetailKeepsComparisonSeparateFromFailureAttribution(t *testing.T) {
	watch := core.ProjectBranchWatch{ProjectName: "Example", Repository: "example/game"}
	head := strings.Repeat("a", 40)
	green := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name       string
		lastGreen  string
		comparison string
	}{
		{"different last green", green, "/compare/bbbbbbbbbbbb...aaaaaaaaaaaa"},
		{"same head passed previously", head, ""},
		{"no last green", "", "there is no last-green comparison"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := branchDetail(watch, "develop", head, tc.lastGreen, []string{"Validation"})
			if !strings.Contains(detail, "develop is red at aaaaaaaaaaaa: Validation failed.") ||
				!strings.Contains(detail, "before attributing a failure to a PR") ||
				strings.Contains(detail, "inherits the break") ||
				strings.Contains(detail, "the break is in") {
				t.Fatal(detail)
			}
			if tc.comparison == "" {
				if strings.Contains(detail, "/compare/") {
					t.Fatal(detail)
				}
			} else if !strings.Contains(detail, tc.comparison) {
				t.Fatal(detail)
			}
		})
	}
}
