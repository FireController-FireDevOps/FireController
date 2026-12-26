package reviewprovider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// GitHub stamps a review's inline roots as it writes them, after the review's
// submitted_at: one second for five roots (opencode-worker #2), up to two
// seconds for 26 roots (FireController #137). The roots are bound to their
// review by ID, so both real reviews decode to complete inventories.
func TestHostedRootsStampedAfterSubmissionBelongToTheirReview(t *testing.T) {
	for file, findings := range map[string]int{
		"testdata/coderabbit-hosted-next-second-roots.json":  5,
		"testdata/coderabbit-hosted-late-stamped-roots.json": 27,
	} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var c realHostedCapture
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		submitted := c.Snapshot.Reviews[0].SubmittedAt
		late := false
		for _, root := range c.Snapshot.ReviewComments {
			late = late || root.CreatedAt.After(submitted)
		}
		if !late {
			t.Fatalf("%s: fixture no longer has a root stamped after %s", file, submitted)
		}
		got, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if err != nil || !got.Complete || got.Publication.Reason != "publication_inventory_attributed" || len(got.Findings) != findings {
			t.Fatalf("%s: complete=%v reason=%s/%s findings=%d err=%v", file, got.Complete, got.Reason, got.Publication.Reason, len(got.Findings), err)
		}
	}
}

// CodeRabbit can list a body-only "Additional comments · N" group under
// "#### Inline Comments" beside grouped architecture rows, with no inline
// comment attached (FireMUD #3580). All four findings import, the additional
// item with the severity its location line names.
func TestHostedCompactAdditionalGroupImports(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	var c realHostedCapture
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	got, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
	if err != nil || !got.Complete || got.Publication.State != "attributed" || len(got.Findings) != 4 {
		t.Fatalf("complete=%v reason=%s/%s findings=%d err=%v", got.Complete, got.Reason, got.Publication.Reason, len(got.Findings), err)
	}
	kinds := map[string]int{}
	for _, f := range got.Findings {
		kinds[f.Kind]++
		if f.Kind == "additional" && (f.Severity == "" || f.Severity == "unknown" || f.Path == "") {
			t.Fatalf("additional item lost its severity or location: %+v", f)
		}
	}
	if kinds["architecture"] != 3 || kinds["additional"] != 1 {
		t.Fatalf("kinds %v", kinds)
	}
}

// CodeRabbit names several sources in one label, and may close a proposed fix
// on the fingerprint's own line (FireMUD #3597 and FireController #223, 22 Dec
// 2026). Neither loses the item.
func TestHostedCompactAdditionalMarkerForms(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	const marker, one = "<!-- cr-comment:v1:6ccfb1a759c56d28b7bdc44b -->", "<div><em>Source: Path instructions</em></div>"
	for name, form := range map[string]string{
		"several sources": marker + "<div><em>Sources: Coding guidelines, Path instructions</em></div>",
		"proposed fix":    "<details>\n<summary>Proposed fix</summary><pre><code>-a\n+b\n</code></pre>\n</details>" + marker + one,
	} {
		var c realHostedCapture
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		changed := false
		for i := range c.Snapshot.Reviews {
			body := &c.Snapshot.Reviews[i].Body
			changed = changed || strings.Contains(*body, marker+one)
			*body = strings.Replace(*body, marker+one, form, 1)
		}
		got, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if !changed || err != nil || !got.Complete || len(got.Findings) != 4 {
			t.Fatalf("%s: changed=%v complete=%v reason=%s findings=%d err=%v", name, changed, got.Complete, got.Reason, len(got.Findings), err)
		}
	}
}

// A group whose label and items the reader does not know is not silently
// dropped: the import says how many listed findings it could not read.
func TestHostedUnknownGroupIsReported(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	const inline = "#### Inline Comments\n"
	const unknown = "#### New section\n\n<details>\n<summary>&nbsp;&nbsp;<sub><picture><img alt=\"New kind\" src=\"x.svg\" /></picture></sub> · 2</summary>\n\nTwo items in a new layout.\n\n</details>\n\n"
	for name, want := range map[string]int{"": 0, unknown: 1} {
		var c realHostedCapture
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		changed := false
		for i := range c.Snapshot.Reviews {
			body := &c.Snapshot.Reviews[i].Body
			changed = changed || strings.Contains(*body, inline)
			*body = strings.Replace(*body, inline, name+inline, 1)
		}
		got, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if !changed || err != nil || !got.Complete || len(got.Findings) != 4 || len(got.CoverageLimits) != want ||
			want == 1 && !strings.Contains(got.CoverageLimits[0], "lists 2 more findings") {
			t.Fatalf("changed=%v complete=%v reason=%s findings=%d limits=%v err=%v", changed, got.Complete, got.Reason, len(got.Findings), got.CoverageLimits, err)
		}
	}
}
