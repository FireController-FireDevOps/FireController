package reviewprovider

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Real public FireMUD Hosted captures and their pre-trigger baselines, trimmed
// to the trigger, replies, reviews and roots the decoder reads. They cover
// CodeRabbit's "posted (N)" count heading with Outside diff range and Minor
// comments sections, a split review whose first part has no outside
// section, and CodeRabbit's December 2026 "actionable-findings-layout" with no
// count heading (FireController #134, marked and unmarked runs).
type realHostedCapture struct {
	Source          string                    `json:"source"`
	Intent          HostedTriggerIntent       `json:"intent"`
	PostingActor    Author                    `json:"posting_actor"`
	ProviderActor   Author                    `json:"provider_actor"`
	EarliestPosting time.Time                 `json:"earliest_posting"`
	Snapshot        HostedPublicationSnapshot `json:"snapshot"`
	Baseline        HostedPublicationSnapshot `json:"baseline"`
}

func loadRealHostedCaptures(t *testing.T) []realHostedCapture {
	t.Helper()
	raw, err := os.ReadFile("testdata/coderabbit-hosted-reviews.json")
	if err != nil {
		t.Fatal(err)
	}
	var captures []realHostedCapture
	if err := json.Unmarshal(raw, &captures); err != nil || len(captures) != 5 {
		t.Fatal("fixture unreadable", err, len(captures))
	}
	return captures
}

func TestHostedRealReviewsDecodeCurrentCodeRabbitShapes(t *testing.T) {
	captures := loadRealHostedCaptures(t)
	for i, want := range []struct {
		reason   string
		findings int
	}{
		{"publication_inventory_attributed", 7},       // marked, "posted (5)", outside diff
		{"submitted_review_inventory_attributed", 12}, // "posted (11)", minor comments
		{"submitted_review_inventory_attributed", 21}, // split; first part has no outside section
		{"publication_inventory_attributed", 16},      // actionable-findings-layout, marked
		{"submitted_review_inventory_attributed", 7},  // actionable-findings-layout, 6 inline + 1 outside diff
	} {
		c := captures[i]
		got, err := ExtractHostedFindingsWithBaseline(c.Snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if err != nil || !got.Complete || got.Publication.Reason != want.reason || len(got.Findings) != want.findings {
			t.Fatalf("%s: complete=%v reason=%s findings=%d err=%v", c.Source, got.Complete, got.Publication.Reason, len(got.Findings), err)
		}
	}
}

// No CodeRabbit wording or block order is a fact. Every real capture must
// still decode to the same findings after its review bodies are reworded,
// reordered or given unknown blocks; only the fingerprinted items, the Run
// ID, the head, the selected file list and the API's inline roots count.
func TestHostedRealReviewsSurviveLayoutChanges(t *testing.T) {
	headings := regexp.MustCompile(`(?m)^(## [^\n]+|\*\*Actionable comments posted[^\n]*\*\*)$`)
	unknown := "<details>\n<summary>🧪 A section CodeRabbit added later: 3</summary>\n\nSome new **bold** text and a `code span`.\n\n</details>\n\n"
	mutations := map[string]func(string) string{
		"reworded headings": func(body string) string { return headings.ReplaceAllString(body, "## Things worth a look") },
		"unknown block":     func(body string) string { return strings.Replace(body, "\n<details>", "\n"+unknown+"<details>", 1) },
		"unknown divider": func(body string) string {
			return strings.Replace(body, "\n---\n", "\n---\n\n> [!NOTE]\n> A new banner.\n\n", 1)
		},
	}
	for i, c := range loadRealHostedCaptures(t) {
		want, err := ExtractHostedFindingsWithBaseline(c.Snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if err != nil || !want.Complete {
			t.Fatalf("%d: original capture incomplete: %s", i, want.Reason)
		}
		for name, mutate := range mutations {
			snapshot := c.Snapshot
			snapshot.Reviews = append([]HostedReview(nil), c.Snapshot.Reviews...)
			for j := range snapshot.Reviews {
				if publicationActor(snapshot.Reviews[j].Author, c.ProviderActor) {
					snapshot.Reviews[j].Body = mutate(snapshot.Reviews[j].Body)
				}
			}
			got, err := ExtractHostedFindingsWithBaseline(snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
			if err != nil || !got.Complete || len(got.Findings) != len(want.Findings) {
				t.Fatalf("%s, %s: complete=%v reason=%s/%s findings=%d want %d err=%v", c.Source, name, got.Complete, got.Reason, got.Publication.Reason, len(got.Findings), len(want.Findings), err)
			}
			located := map[string]string{}
			for _, finding := range want.Findings {
				located[finding.Fingerprint] = hostedFindingLocation(finding)
			}
			for _, finding := range got.Findings {
				if where, ok := located[finding.Fingerprint]; !ok || where != hostedFindingLocation(finding) {
					t.Fatalf("%s, %s: %s at %s, want %q", c.Source, name, finding.Fingerprint, hostedFindingLocation(finding), where)
				}
				delete(located, finding.Fingerprint) // each finding once
			}
		}
	}
}

// A finding may quote CodeRabbit's own markup, above all in this repository.
// FireController #226 (22 Dec 2026) lost six findings because one inline comment
// wrote about the `cr-comment` marker. Whatever a finding says, every finding
// must keep its title, severity and location.
func TestHostedFindingTextNeverHidesFindings(t *testing.T) {
	captures := loadRealHostedCaptures(t)
	raw, err := os.ReadFile("testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	var compact realHostedCapture
	if err := json.Unmarshal(raw, &compact); err != nil {
		t.Fatal(err)
	}
	marker := regexp.MustCompile(`(?m)^((?:> ?)*)(<!-- cr-comment:v1:)`)
	facts := func(got HostedFindingInventory) map[string]string {
		result := map[string]string{}
		for _, f := range got.Findings {
			key := f.Fingerprint
			if !strings.Contains(f.Detail, "cr-comment:v1:"+key) {
				key = f.Title // The fingerprint of an unmarked item is its text.
			}
			result[key] += strings.Join([]string{f.Kind, f.Title, f.Severity, hostedFindingLocation(f)}, "|") + "\n"
		}
		return result
	}
	for _, c := range append(captures, compact) {
		want, err := ExtractHostedFindingsWithBaseline(c.Snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
		if err != nil || !want.Complete || len(want.CoverageLimits) != 0 {
			t.Fatalf("%s: original capture incomplete: %s", c.Source, want.Reason)
		}
		for _, text := range []string{
			"A standalone `cr-comment` marker is refused.",
			"A plain cr-comment mention.",
			"The marker `<!-- cr-comment:v1:0123456789abcdef01234567 -->` names a finding.",
			"An opener such as `<!--` hides the rest.",
			"<div>The <code>&lt;!-- cr-comment:v1:0123456789abcdef01234567 --&gt;</code> marker names a finding.</div>",
			"The `<details>` and `</blockquote>` tags close a block.",
			"The heading says Additional comments, Duplicate comments or Outside diff range comments.",
			"The `## Review comments` heading and the `actionable-inline:` list changed.",
		} {
			snapshot, changed := c.Snapshot, 0
			add := func(body string) string {
				changed += len(marker.FindAllString(body, -1))
				return marker.ReplaceAllString(body, "${1}"+text+"\n${1}\n${1}${2}")
			}
			snapshot.Reviews = append([]HostedReview(nil), c.Snapshot.Reviews...)
			for i := range snapshot.Reviews {
				snapshot.Reviews[i].Body = add(snapshot.Reviews[i].Body)
			}
			snapshot.ReviewComments = append([]ReviewComment(nil), c.Snapshot.ReviewComments...)
			for i := range snapshot.ReviewComments {
				snapshot.ReviewComments[i].Body = add(snapshot.ReviewComments[i].Body)
			}
			got, err := ExtractHostedFindingsWithBaseline(snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
			if err != nil || changed == 0 || !got.Complete || len(got.CoverageLimits) != 0 || !reflect.DeepEqual(facts(got), facts(want)) {
				t.Errorf("%s, %q: changed=%d complete=%v reason=%s/%s findings=%d want %d limits=%v err=%v", c.Source, text, changed, got.Complete, got.Reason, got.Publication.Reason, len(got.Findings), len(want.Findings), got.CoverageLimits, err)
			}
		}
	}
}

// One inline comment the reader cannot make out costs only itself: the
// findings in the review body are still read (FireController #226).
func TestHostedUnreadableInlineKeepsBodyFindings(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	var c realHostedCapture
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	want, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
	if err != nil || !want.Complete {
		t.Fatalf("original incomplete: %s", want.Reason)
	}
	publication := want.Publication
	publication.lenient = true
	publication.Roots = []ReviewComment{{ID: 1, ReviewID: publication.Batches[0].ID, Path: "a.go", Body: "**Broken**\n\n<!-- cr-comment:v1:short -->\n"}}
	got := decodeHostedFindings(publication)
	// It imports as raw text. The review's list never counted it, so the hold stays.
	if !got.Complete || len(got.Findings) != len(want.Findings)+1 || got.Findings[len(want.Findings)].Kind != HostedUnrecognisedKind || len(got.CoverageLimits) != 2 || !strings.Contains(got.CoverageLimits[1], "finding_fingerprint_invalid") {
		t.Fatalf("complete=%v reason=%s findings=%d want %d limits=%v", got.Complete, got.Reason, len(got.Findings), len(want.Findings), got.CoverageLimits)
	}
}

// A fingerprinted summary finding that cannot be located is a lost finding:
// the import must stay incomplete so the lane blocks for attention.
func TestHostedUnreadableMarkedFindingStaysIncomplete(t *testing.T) {
	c := loadRealHostedCaptures(t)[4]
	snapshot := c.Snapshot
	snapshot.Reviews = append([]HostedReview(nil), c.Snapshot.Reviews...)
	changed := false
	for j := range snapshot.Reviews {
		body := snapshot.Reviews[j].Body
		if strings.Contains(body, "<code>internal/server/event_stream.go</code>, lines <code>53</code>") {
			snapshot.Reviews[j].Body = strings.Replace(body, "<code>internal/server/event_stream.go</code>, lines <code>53</code>", "the event stream", 1)
			changed = true
		}
	}
	if !changed {
		t.Fatal("fixture no longer carries the outside-diff location")
	}
	got, _ := ExtractHostedFindingsWithBaseline(snapshot, c.Baseline, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
	if got.Complete {
		t.Fatalf("unlocated marked finding accepted: %d findings", len(got.Findings))
	}
}

func hostedFindingLocation(f HostedFinding) string {
	if f.StartLine == nil || f.EndLine == nil {
		return f.Path
	}
	return fmt.Sprintf("%s:%d-%d", f.Path, *f.StartLine, *f.EndLine)
}

// layoutOnly names table cases that change only CodeRabbit's wording or
// layout. Since 2 Dec 2026 such changes must still import every fingerprinted
// finding; only lost markers, unplaceable findings, disagreeing recognised
// counts and attribution facts keep an import incomplete.
func requireLayoutTolerated(t *testing.T, got HostedFindingInventory) {
	t.Helper()
	if !got.Complete || len(got.Findings) == 0 {
		t.Fatalf("layout-only change made the import incomplete: %s/%s", got.Reason, got.Publication.Reason)
	}
	for _, finding := range got.Findings {
		if finding.Fingerprint == "" || finding.Path == "" {
			t.Fatalf("layout-only change lost a finding location: %+v", finding)
		}
	}
}

func layoutOnly(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// Facts that contradict the review's own claims refuse the lenient reading,
// wherever they stand in the body.
func TestLooseReviewRefusesContradictingFacts(t *testing.T) {
	var body, head string
	for _, c := range loadRealHostedCaptures(t) {
		for _, review := range c.Snapshot.Reviews {
			if _, _, selected, ok := parseSubmittedReviewLoose(review.Body, review.HeadSHA); ok && len(selected) > 1 {
				body, head = review.Body, review.HeadSHA
			}
		}
	}
	at := regexp.MustCompile(`(?m)^<summary>.*Files selected for processing.*\n`).FindStringIndex(body)
	if at == nil {
		t.Fatal("no captured review with selected files")
	}
	insert := func(text string) string { return body[:at[1]] + text + body[at[1]:] }
	file := standingFileLine(t, body[at[1]:])
	for _, prose := range []string{"Preserve the Actionable comments posted label.", "Preserve the Actionable comments\nposted label."} {
		if _, _, _, ok := parseSubmittedReviewLoose(insert(prose+"\n"), head); !ok {
			t.Errorf("ordinary prose blocked review: %q", prose)
		}
	}
	if _, _, _, ok := parseSubmittedReviewLoose(insert("\n\n"), head); !ok {
		t.Fatal("the captured review no longer reads")
	}
	for name, changed := range map[string]string{
		"another commit among the files": insert("- **Commit**: https://github.com/o/r/commit/" + strings.Repeat("0", 40) + "\n"),
		"a count in other words":         strings.Replace(body, "\n", "\n**Actionable comments: 3**\n", 1),
		"a count over three lines":       insert("**Actionable\ncomments\nposted: 3**\n"),
		"count with HTML space":          insert("**Actionable&nbsp;comments posted: 3**\n"),
		"quoted HTML space":              insert("**Actionable&amp;nbsp;comments posted: 3**\n"),
		"a count over two lines":         strings.Replace(body, "\n", "\n**Actionable comments\nposted: 3**\n", 1),
		"a count in formatted words":     strings.Replace(body, "\n", "\nActionable **comments** posted: 3\n", 1),
		"a formatted count over lines":   strings.Replace(body, "\n", "\nActionable **comments**\nposted: 3\n", 1),
		"one file only in an example":    body[:at[1]] + strings.Replace(body[at[1]:], file, "<details>\n<summary>Example</summary>\n\n"+file+"\n\n</details>", 1),
		"one file only quoted":           body[:at[1]] + strings.Replace(body[at[1]:], file, "> "+file, 1),
	} {
		if _, _, _, ok := parseSubmittedReviewLoose(changed, head); ok {
			t.Errorf("%s accepted", name)
		}
	}
}

func standingFileLine(t *testing.T, text string) string {
	t.Helper()
	for _, line := range strings.Split(text, "\n") {
		if standingFile.MatchString(line) {
			return line
		}
	}
	t.Fatal("no selected file line")
	return ""
}

// A location in a code example is not the finding's own.
func TestFindingProseLeavesOutCodeExamples(t *testing.T) {
	lines, _ := findingLines("Broken.\n\n<!-- <code>hidden.go</code>, lines <code>2</code> -->\n```html\n<code>example.go</code>, lines <code>1</code>\n```\n\n<code>real.go</code>, lines <code>7</code>\n")
	if loc := fallbackHTMLLocation.FindStringSubmatch(findingProse(lines)); loc == nil || loc[1] != "real.go" {
		t.Fatal(loc)
	}
}

// The heading that ends a grouped item names the next group's severity.
func TestGroupedItemKeepsItsOwnSeverity(t *testing.T) {
	result := HostedFindingInventory{Complete: true}
	d := findingDecoder{inventory: &result, seen: map[string]bool{}}
	f := summaryFallback{d: &d, review: HostedReview{ID: 1, Body: "`3-4`: **Broken.** See `other.go:18`.\n"}, kind: "additional", path: "a.go", declared: map[string]int{}, decoded: map[string]int{}, pendingSeverity: "high", severity: "low"}
	f.lines, _ = findingLines(f.review.Body)
	f.flush(0)
	if len(result.Findings) != 1 || result.Findings[0].Severity != "high" || result.Findings[0].Path != "a.go" || f.severity != "low" {
		t.Fatalf("%+v, next %s", result, f.severity)
	}
}
