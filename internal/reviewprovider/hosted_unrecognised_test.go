package reviewprovider

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// A finding whose layout the reader does not know imports as raw text, to be
// decided like any other. The hold stays only when the review lists more than
// was found.
func TestHostedUnrecognisedFindingsImportAsRawText(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	const (
		inline   = "#### Inline Comments\n"
		mark     = "6ccfb1a759c56d28b7bdc44b"
		location = "<div><code>design/project-management/implementation-tracking/world-runtime-and-movement.md</code>, lines <code>262</code> · <strong>Functional Correctness</strong> · <strong>Minor</strong> · <strong>Low value</strong></div>"
		// Its nested list must not become findings of their own.
		items = "<ol>\n<li><div><strong>First new item.</strong></div>\n<div>Steps:</div>\n<ul>\n<li>Do one thing.</li>\n<li>Do another.</li>\n</ul>\n</li>\n<li><div><strong>Second new item.</strong></div>\n<div>`b.go` is wrong.</div></li>\n</ol>\n"
	)
	group := func(count, alt string) string {
		return "#### New section\n\n<details>\n<summary>&nbsp;&nbsp;<sub><picture><img alt=\"" + alt + "\" src=\"x.svg\" /></picture></sub> · " + count + "</summary>\n\n" + items + "\n</details>\n\n" + inline
	}
	type want struct {
		titles     []string
		severity   string
		held       bool
		unlocated  bool
		fromReview string
	}
	for name, tc := range map[string]struct {
		edits map[string]string
		want  want
	}{
		"unlocated item": {map[string]string{location: "<div>In the tracker.</div>"}, want{titles: []string{"Align the World runtime proof description."}, severity: "unknown", unlocated: true, fromReview: mark}},
		"stated severity": {map[string]string{location: "<div>In the tracker · <strong>Functional Correctness</strong> · <strong>Minor</strong> · <strong>Low value</strong></div>"},
			want{titles: []string{"Align the World runtime proof description."}, severity: "low", unlocated: true, fromReview: mark}},
		"unknown group":          {map[string]string{inline: group("2", "New kind")}, want{titles: []string{"First new item.", "Second new item."}, severity: "unknown", unlocated: true}},
		"more listed than found": {map[string]string{inline: group("3", "New kind")}, want{held: true}},
		"one found, one group unread": {map[string]string{location: "<div>In the tracker.</div>", inline: group("3", "New kind")},
			want{titles: []string{"Align the World runtime proof description."}, severity: "unknown", unlocated: true, fromReview: mark, held: true}},
	} {
		t.Run(name, func(t *testing.T) {
			var c realHostedCapture
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			for from, to := range tc.edits {
				changed := false
				for i := range c.Snapshot.Reviews {
					body := &c.Snapshot.Reviews[i].Body
					changed = changed || strings.Contains(*body, from)
					*body = strings.Replace(*body, from, to, 1)
				}
				if !changed {
					t.Fatal("the recording no longer has", from)
				}
			}
			got, err := ExtractHostedFindingsLenient(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
			if err != nil || !got.Complete {
				t.Fatalf("complete=%v reason=%s/%s err=%v", got.Complete, got.Reason, got.Publication.Reason, err)
			}
			titles := []string{}
			for _, f := range got.Findings {
				if f.Kind != HostedUnrecognisedKind {
					continue
				}
				title, marked := strings.CutPrefix(f.Title, HostedLayoutUnrecognised)
				titles = append(titles, title)
				if !marked || f.Severity != tc.want.severity && (f.Severity != "" || tc.want.severity != "unknown") || (f.Path == "") != tc.want.unlocated || !strings.Contains(f.Detail, title) || tc.want.fromReview != "" && f.Fingerprint != tc.want.fromReview {
					t.Errorf("raw finding %+v", f)
				}
			}
			if strings.Join(titles, "|") != strings.Join(tc.want.titles, "|") {
				t.Errorf("raw findings %q, want %q", titles, tc.want.titles)
			}
			limits := strings.Join(got.CoverageLimits, "\n")
			if strings.Contains(limits, HostedFindingsMissing) != tc.want.held || strings.Contains(limits, HostedLayoutUnrecognised) != (len(tc.want.titles) > 0) {
				t.Errorf("limits %q", got.CoverageLimits)
			}
		})
	}
}

// An inline comment keeps the identity a proper reading gives it, so reading
// it again never makes a second finding.
func TestHostedUnrecognisedInlineKeepsItsIdentity(t *testing.T) {
	const mark = "980ae88a4438334109cd35c5"
	line := int64(8)
	root := func(body string) ReviewComment {
		return ReviewComment{ID: 7, ReviewID: 1, Path: "a.go", Side: "RIGHT", OriginalLine: &line, Body: body}
	}
	proper := decodeHostedFindings(HostedPublication{State: "attributed", Roots: []ReviewComment{root("**Minor** · **Functional Correctness**\n\n**Broken.**\n\nText.\n\n<!-- cr-comment:v1:" + mark + " -->\n")}})
	if len(proper.Findings) != 1 || proper.Findings[0].Kind != "inline" {
		t.Fatalf("%s %+v", proper.Reason, proper.Findings)
	}
	d := findingDecoder{inventory: &HostedFindingInventory{}, seen: map[string]bool{}}
	publication := HostedPublication{Roots: []ReviewComment{root("**Broken.**\n\nText.\n\n<!-- cr-comment:v1:" + mark + " -->\n")}}
	d.recoverUnread(publication)
	d.recoverUnread(publication) // The same text is never taken twice.
	if len(d.inventory.Findings) != 1 {
		t.Fatalf("%+v", d.inventory.Findings)
	}
	got, want := d.inventory.Findings[0], proper.Findings[0]
	if got.Kind != HostedUnrecognisedKind || got.SourceKey != want.SourceKey || got.Fingerprint != want.Fingerprint || got.Path != want.Path || *got.EndLine != line {
		t.Fatalf("raw %+v, proper %+v", got, want)
	}
}
