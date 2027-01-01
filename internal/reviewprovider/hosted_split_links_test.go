package reviewprovider

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The summary lists findings from both batches in severity order, not the
// order in which GitHub returned their inline comments (#271–273).
func TestHostedSplitFindingLinks(t *testing.T) {
	link := func(n int) string {
		return fmt.Sprintf(`<li><a href="https://app.coderabbit.ai/change-stack/example/controller/pull/1/commits/%s/runs/%s/files?file=x.go#finding-%024x">Title</a><!-- actionable-inline:%064x --></li>`, strings.Repeat("a", 40), standingTestRun, n, n)
	}
	split := func(t *testing.T, rows string) hfFixture {
		summary := hostedActionableLayoutMarker + "\n\n## Review comments\n\n#### Inline Comments\n\n" +
			"<details>\n<summary>&nbsp;&nbsp;<sub><picture></picture></sub> · 2</summary>\n<ol>\n" + rows + "\n</ol>\n</details>"
		f := hfNew(t, []string{hfInline(1), hfInline(2)}, summary)
		first := &f.snapshot.Reviews[0]
		first.Body = strings.TrimPrefix(first.Body, "**Actionable comments posted: 2**\n\n")
		first.Body = strings.Replace(first.Body, "batch=1/1", "batch=1/2", 1)
		second := *first
		second.ID, second.SubmittedAt = 402, first.SubmittedAt.Add(time.Second)
		second.Body = strings.Replace(first.Body, summary, "**Review continued from previous batch...**", 1)
		second.Body = strings.Replace(second.Body, "batch=1/2", "batch=2/2", 1)
		f.snapshot.Reviews = append(f.snapshot.Reviews, second)
		f.snapshot.ReviewComments[1].ReviewID = second.ID
		return f
	}
	rows := link(2) + "\n" + link(1)
	t.Run("historical root", func(t *testing.T) {
		f := split(t, rows)
		old := f.snapshot.Reviews[0]
		old.ID, old.Body, old.SubmittedAt = 400, "Earlier review", f.earliest.Add(-time.Hour)
		root := f.snapshot.ReviewComments[0]
		root.ID, root.ReviewID, root.CreatedAt, root.UpdatedAt = 500, old.ID, old.SubmittedAt, old.SubmittedAt
		f.snapshot.Reviews = append(f.snapshot.Reviews, old)
		f.snapshot.ReviewComments = append(f.snapshot.ReviewComments, root)
		hfWant(t, f, true, 2)
		f.snapshot.ReviewComments[2].UpdatedAt = f.snapshot.Reviews[0].SubmittedAt
		if f.extract(t).Complete {
			t.Fatal("ignored a current edit of an earlier root")
		}
	})
	got := hfWant(t, split(t, rows), true, 2)
	if len(got.CoverageLimits) != 0 || got.Findings[1].ReviewID != 402 {
		t.Fatalf("unexpected coverage or batch binding: %v", got.CoverageLimits)
	}
	plain := fmt.Sprintf(`<li><!-- actionable-inline:%064x --><a href="https://github.com/example/controller/pull/1#discussion_r1">Title</a></li>`+"\n", 1)
	hfWant(t, split(t, plain+plain), true, 2)
	hfWant(t, split(t, rows+"\n</ol>\nThe #finding- fragment names a finding.\n<ol>"), true, 2)
	for name, bad := range map[string]string{
		"joined extra":             rows + link(3),
		"malformed extra":          rows + "\n" + strings.TrimSuffix(link(3), "</li>"),
		"unlinked with a lost row": plain + plain + strings.TrimSuffix(link(3), "</li>"),
		"equal count wrong ID":     link(3) + "\n" + link(1),
		"duplicate":                link(1) + "\n" + link(1),
		"missing":                  link(1),
		"wrong head":               strings.Replace(rows, strings.Repeat("a", 40), strings.Repeat("b", 40), 1),
		"example":                  link(1) + "\n```\n" + link(2) + "\n```",
	} {
		t.Run(name, func(t *testing.T) {
			f := split(t, bad)
			if f.extract(t).Complete {
				t.Fatal("credited an unproven list")
			}
			partial, err := ExtractHostedFindingsLenient(f.snapshot, f.intent, f.poster, f.bot, f.earliest)
			if err == nil && partial.Complete && len(partial.CoverageLimits) == 0 {
				t.Fatal("lenient import lost the warning")
			}
		})
	}
}
