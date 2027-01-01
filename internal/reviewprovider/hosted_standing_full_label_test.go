package reviewprovider

import (
	"strings"
	"testing"
)

// The risk label can show a full SHA without an icon (#269). It must match
// through the last digit, and the zero claim remains independent.
func TestHostedStandingFullRiskLabel(t *testing.T) {
	head := strings.Repeat("c", 40)
	before, _, _ := strings.Cut(standingTestBody(head, strings.Repeat("b", 40)), "<details>\n<summary><strong>Merge Risk:")
	label := "**Merge Risk:** **Minimal** · up to `" + head + "`"
	body := before + "<!-- final_review_risk_start -->\n<!-- final_review_risk_label\n" + label + "\n-->\n" +
		`<!-- final_review_risk_coverage:{"sourceCommitId":"` + head + `","coveredCommitId":"` + head + `","kind":"reviewed"} -->` +
		"\nAssessment text.\n<!-- final_review_risk_end -->"
	if got, ok := parseStandingZero(body); !ok || got.HeadSHA != head {
		t.Fatal("full label with exact coverage and zero was not recognised")
	}
	for name, bad := range map[string]string{
		"scope same prefix": strings.Replace(body, head, head[:39]+"d", 1),
		"label same prefix": strings.Replace(body, label, strings.Replace(label, head, head[:39]+"d", 1), 1),
		"label truncated":   strings.Replace(body, label, strings.Replace(label, head, head[:39], 1), 1),
		"scope truncated":   strings.Replace(body, head, head[:39], 1),
		"no zero":           strings.Replace(body, "No actionable comments were generated in the recent review. 🎉", "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := parseStandingZero(bad); ok {
				t.Fatal("unproven zero")
			}
		})
	}
}
