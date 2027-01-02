package reviewprovider

import (
	"fmt"
	"strings"
	"testing"
)

// Synthetic standing summary with four bare details bodies. The risk panel
// still uses its own wrapped grammar.
func compactStandingBody(head, base string) string {
	block := func(label, body string) string {
		return "<details>\n<summary><strong>" + label + "</strong></summary>\n" + body + "\n</details>"
	}
	config := strings.NewReplacer("CONFIG_HEAD", head, "CONFIG_SHORT", head[:7]).Replace(standingExpandedConfig)
	config += "- **Review profile**: ASSERTIVE\n- **Plan**: Advanced\n- **Run ID**: `" + standingTestRun + "`"
	var files []string
	for i := range 9 {
		files = append(files, fmt.Sprintf("* `pkg/file%d.go`", i))
	}
	recent := block("ℹ️ Recent review info", "<!-- review_info_content -->\n"+
		block("⚙️ Run configuration", config)+"\n"+
		block("📥 Commits", hostedScopeDeclaration(base, head))+"\n"+
		block("📒 Files selected for processing: 9", strings.Join(files, "\n"))+"\n"+
		"**Included review availability:** This review used your included allowance. Your plan provides up to 1 included review per hour; 0 remain after this review.")
	_, risk := standingTestRootBody(head, base)
	risk = strings.Replace(risk, "up to `"+head[:5]+"`", "up to `"+head+"`", 1)
	return "<!-- This is an auto-generated comment: summarize by coderabbit.ai -->\n" +
		standingStatusEnvelope() + standingRecentStart + "\n<h6>\n" + decoratedStandingBody(recent, true) + "\n</h6>\n" + standingRecentEnd +
		"\n<details>\n<summary><strong>Risk details</strong></summary>\n<dl>\n<dd>\n<br>\n\nAssessed commit `" + head[:12] + "`.\n\n" + risk + "\n</dd>\n</dl>\n</details>"
}

func TestHostedStandingCompactRecentInfo(t *testing.T) {
	s, baseline, intent, poster, bot, earliest := annotationBaselineFixture(t)
	base := strings.Repeat("b", 40)
	body := compactStandingBody(intent.HeadSHA, base)
	s.IssueComments[1].Body = body
	got, err := ExtractHostedFindingsWithBaseline(s, baseline, intent, poster, bot, earliest)
	if err != nil || !got.Complete || got.Publication.StandingZero == nil || len(got.Findings) != 0 {
		t.Fatal("compact summary lost zero inventory", got.Reason, err)
	}
	zero := got.Publication.StandingZero
	if zero.HeadSHA != intent.HeadSHA || zero.BaseSHA != base || zero.ProviderRunID != standingTestRun ||
		zero.SelectedFiles != 9 || zero.IgnoredFiles != 0 || zero.Summary.Body != body || zero.Summary.ID != s.IssueComments[1].ID {
		t.Fatal("compact summary lost comparison, run, inventory or original source")
	}
	if _, ok := parseStandingMetadata(strings.Replace(body, standingStatusEnvelope(), "", 1), false); ok {
		t.Fatal("compact layout supplied metadata for a different publication")
	}
	if _, ok := parseStandingZero(strings.Replace(body, "<!-- review_info_content -->\n", "", 1)); !ok {
		t.Fatal("optional presentation marker became mandatory")
	}
}

func TestHostedStandingCompactRecentInfoRefusesMalformed(t *testing.T) {
	head, base := strings.Repeat("c", 40), strings.Repeat("b", 40)
	body := compactStandingBody(head, base)
	if _, ok := parseStandingZero(body); !ok {
		t.Fatal("valid compact fixture must parse before mutations")
	}
	comparison := hostedScopeDeclaration(base, head)
	section := func(start, end string) string {
		_, tail, found := strings.Cut(body, start)
		inside, _, closed := strings.Cut(tail, end)
		if !found || !closed {
			t.Fatal("missing fixture section", start)
		}
		return start + inside
	}
	outer := section("<!-- review_info_content -->", "\n</details>\n</h6>")
	files := section("* `pkg/file0.go`", "\n</details>")
	const availability = "**Included review availability:**"
	const extra = "<details>\n<summary><strong>💤 Files with no reviewable changes: 1</strong></summary>\n* pkg/file0.go\n</details>\n"
	for _, tc := range []struct{ name, from, to string }{
		{"mixed inner", comparison, "<dl>\n<dd>\n" + comparison + "\n</dd>\n</dl>"},
		{"mixed outer", outer, "<dl>\n<dd>\n" + outer + "\n</dd>\n</dl>"},
		{"wrapped files", files, "<dl>\n<dd>\n" + files + "\n</dd>\n</dl>"},
		{"extra inventory", availability, extra + availability},
		{"partial wrapper", comparison, "<dl>\n" + comparison + "\n</dl>"},
		{"extra break", comparison, "<br>\n" + comparison},
		{"missing close", "</details>", ""},
		{"wrong label", "Run configuration", "Run settings"},
		{"reordered fields", "- **Review profile**: ASSERTIVE\n- **Plan**: Advanced", "- **Plan**: Advanced\n- **Review profile**: ASSERTIVE"},
		{"run", standingTestRun, "unknown"},
		{"short comparison", comparison, hostedScopeDeclaration(base, head[:12])},
		{"coverage", `"coveredCommitId":"` + head, `"coveredCommitId":"` + base},
		{"duplicate path", "file1.go", "file0.go"},
		{"too many paths", "processing: 9", "processing: 8"},
		{"too few paths", "processing: 9", "processing: 10"},
		{"finding claim", "Assessment text.", "Actionable comments posted: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := strings.Replace(body, tc.from, tc.to, 1)
			if bad == body {
				t.Fatal("fixture mutation did not apply")
			}
			if _, ok := parseStandingZero(bad); ok {
				t.Fatal("invalid compact summary accepted")
			}
		})
	}
}
