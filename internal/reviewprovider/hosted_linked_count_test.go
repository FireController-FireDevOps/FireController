package reviewprovider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Since 31 Dec 2026 CodeRabbit heads a review with "#### Actionable comments
// posted: [N](<link>)" (FireController #276, FireMUD #3667). Both real reviews
// import in full, and any other markup around the count reads the same.
func TestHostedLinkedCountImports(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-linked-count.json")
	if err != nil {
		t.Fatal(err)
	}
	var captures []realHostedCapture
	if err := json.Unmarshal(raw, &captures); err != nil || len(captures) != 2 {
		t.Fatal("fixture unreadable", err, len(captures))
	}
	for i, count := range []string{"3", "1"} {
		c := captures[i]
		body := c.Snapshot.Reviews[0].Body
		start := strings.Index(body, "#### Actionable comments posted: [")
		heading, _, _ := strings.Cut(body[start:], "\n")
		read := func(line string) HostedFindingInventory {
			c.Snapshot.Reviews[0].Body = strings.Replace(body, heading, line, 1)
			got, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		for _, line := range []string{
			heading,
			"**Actionable comments posted: " + count + "**",
			"## Actionable comments posted (" + count + ")",
			"### **Actionable comments posted:** [**" + count + "**](https://example.com/a_(b))",
			"**[Actionable comments posted: " + count + "](https://example.com)**",
			`<h4>Actionable comments posted: <a href="https://example.com">` + count + `</a></h4>`,
		} {
			got := read(line)
			if !got.Complete || got.Publication.State != "attributed" || len(got.Findings) != int(count[0]-'0') || len(got.CoverageLimits) != 0 {
				t.Errorf("%s, %s: complete=%v reason=%s/%s findings=%d limits=%v", c.Source, line, got.Complete, got.Reason, got.Publication.Reason, len(got.Findings), got.CoverageLimits)
			}
		}
		// A count that is wrong, unreadable, repeated or only mentioned proves nothing.
		for _, line := range []string{
			strings.Replace(heading, "["+count+"]", "[2]", 1),
			strings.Replace(heading, "["+count+"]", "[several]", 1),
			heading + " and more",
			heading + "\n\n" + heading,
			"Actionable comments posted: " + count,
		} {
			if got := read(line); got.Complete {
				t.Errorf("%s: credited %q", c.Source, line)
			}
		}
	}
}
