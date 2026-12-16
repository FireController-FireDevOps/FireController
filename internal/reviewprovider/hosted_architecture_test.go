package reviewprovider

import (
	"strings"
	"testing"
)

const architectureFixtureBadge = `<sub><picture><source media="(prefers-color-scheme: dark)" srcset="https://example.invalid/minor-dark.svg" /><source media="(prefers-color-scheme: light)" srcset="https://example.invalid/minor.svg" /><img width="72" height="16" alt="Minor" src="https://example.invalid/minor.svg" /></picture></sub> Give the settings example a clearer title`

func TestHostedArchitectureBodyFindingIsRetained(t *testing.T) {
	body := strings.Join([]string{"### Architecture review (1)", architectureStart, architectureFixtureBadge, architectureEnd}, "\n")
	review := HostedReview{ID: 7, Body: body}
	p := HostedPublication{State: "attributed", Batches: []HostedReview{review}, EligibleReviews: []HostedReview{review}}
	if !publicationSummaryOnly(p) {
		t.Fatal("validated rootless inventory was refused")
	}
	got := decodeHostedFindings(p)
	if !got.Complete || len(got.Findings) != 1 {
		t.Fatalf("incomplete: %+v", got)
	}
	f := got.Findings[0]
	if f.Kind != "architecture" || f.Path != "" || f.StartLine != nil || f.EndLine != nil || f.CommentID != 0 || f.ReviewID != 7 || f.Severity != "low" || f.SourceKey != "hosted-review:7:architecture:"+f.Fingerprint {
		t.Fatalf("wrong source: %+v", f)
	}
	for _, invalid := range []string{
		strings.Replace(body, "review (1)", "review (2)", 1),
		strings.Replace(body, architectureEnd, "", 1),
		strings.Replace(body, `alt="Minor"`, `alt="Unknown"`, 1),
		"~~~\n" + body + "\n~~~",
		body + "\nUnexpected unknown layout",
	} {
		review.Body = invalid
		p.Batches[0], p.EligibleReviews[0] = review, review
		if publicationSummaryOnly(p) {
			t.Fatal("unproven summary-only inventory passed")
		}
	}
}

func TestHostedArchitectureKeepsCompleteDetailWithinBound(t *testing.T) {
	detail := "\n\n> Quoted explanation\n\n```text\n  keep this example\n```\n\nLast paragraph."
	const title = "Give the settings example a clearer title"
	body := strings.Join([]string{"### Architecture review (1)", architectureStart, architectureFixtureBadge + detail, architectureEnd}, "\n")
	decode := func(text string) HostedFindingInventory {
		review := HostedReview{ID: 7, Body: text}
		return decodeHostedFindings(HostedPublication{State: "attributed", Batches: []HostedReview{review}, EligibleReviews: []HostedReview{review}})
	}
	got := decode(body)
	if !got.Complete || len(got.Findings) != 1 || got.Findings[0].Detail != title+detail {
		t.Fatalf("did not retain complete detail: %+v", got)
	}
	large := strings.Replace(body, "keep this example", strings.Repeat("x", 16<<10), 1)
	if got := decode(large); got.Complete || len(got.Findings) != 0 {
		t.Fatalf("oversized detail was retained as complete: %+v", got)
	}
}

func TestHostedArchitecturePromptExamplesAreNotAuthoritative(t *testing.T) {
	row := strings.Join([]string{"### Architecture review (1)", architectureStart, architectureFixtureBadge, architectureEnd}, "\n")
	prompt := "<details>\n<summary>🤖 Prompt to fix review comments</summary>\n\n" + row + "\n\n</details>"
	for _, tc := range []struct {
		body     string
		want     int
		complete bool
	}{
		{prompt, 0, true},
		{prompt + "\n\n" + row, 1, true},
		{"<div>\n" + row + "\n</div>", 0, false},
	} {
		review := HostedReview{ID: 7, Body: tc.body}
		p := HostedPublication{State: "attributed", Batches: []HostedReview{review}, EligibleReviews: []HostedReview{review}}
		got := decodeHostedFindings(p)
		if got.Complete != tc.complete || len(got.Findings) != tc.want || publicationSummaryOnly(p) != (tc.want != 0) {
			t.Fatalf("nested example changed finding authority: %+v", got)
		}
	}
}

func TestHostedArchitectureInExtraEligibleReviewCannotDisappear(t *testing.T) {
	primaryBody := strings.Join([]string{"### Architecture review (1)", architectureStart, architectureFixtureBadge, architectureEnd}, "\n")
	extraBody := strings.Replace(primaryBody, "settings example", "queue example", 1)
	primary := HostedReview{ID: 7, Body: primaryBody}
	for _, tc := range []struct {
		name     string
		body     string
		want     int
		complete bool
	}{
		{"inline opening literal before real close", "<details>Example\nUse `<details>` here.</details>\n\n" + extraBody, 2, true},
		{"inline closing literal leaves prompt nested", "<details>Example\nUse `` `</details>` `` here.\n\n" + extraBody + "\n</details>", 1, true},
		{"adjacent prompt paragraphs close implicitly", "<details>\n<p>First paragraph\n<p>Second paragraph\n</details>\n\n" + extraBody, 2, true},
		{"exact top-level row", extraBody, 2, true},
		{"multiline prompt opener retains following top-level row", "<details\n open>Example\n\n" + extraBody + "\n</details>\n\n" + extraBody, 2, true},
		{"details implicitly closes terminal child paragraph", "<details>\n<p>Example\n" + extraBody + "\n</details>\n\n" + extraBody, 2, true},
		{"div ends its terminal paragraph", "<details>Example\n<div>Notes\n<p>Explanation\n</div>\n</details>\n\n" + extraBody, 2, true},
		{"mismatched close cannot pop paragraph or details", "<details>\n<p>Example\n</div>\n</unknown>\n" + extraBody, 1, false},
		{"details cannot skip a required inner close", "<details>\n<div>\n<p>Example\n</details>\n" + extraBody, 1, false},
		{"outer details stays open when inner details closes", "<details>\n<details>\n<p>Example\n</details>\n" + extraBody, 1, false},
		{"top-level row after prose closes block", "<p>Intro\ncontinued</p>\n\n" + extraBody, 2, true},
		{"mismatched suffix leaves prompt open", "<details>Intro\ncontinued</p>\n\n" + extraBody + "\n</details>", 1, true},
		{"inner suffix leaves outer prompt open", "<details><p>Intro\ncontinued</p>\n\n" + extraBody + "\n</details>", 1, true},
		{"wrong row count", strings.Replace(extraBody, "review (1)", "review (2)", 1), 1, false},
		{"missing end", strings.Replace(extraBody, architectureEnd, "", 1), 1, false},
		{"unrecognizable severity", strings.Replace(extraBody, "Minor", "Other", 1), 1, false},
		{"orphan row", strings.TrimPrefix(extraBody, "### Architecture review (1)\n"), 1, false},
		{"nested prompt example", "<details>\n<summary>🤖 Prompt to fix review comments</summary>\n\n" + extraBody + "\n\n</details>", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extra := HostedReview{ID: 8, Body: tc.body}
			p := HostedPublication{
				State: "attributed", Batches: []HostedReview{primary},
				EligibleReviews: []HostedReview{primary, extra},
			}
			got := decodeHostedFindings(p)
			if got.Complete != tc.complete || len(got.Findings) != tc.want || publicationSummaryOnly(p) != tc.complete {
				t.Fatalf("unexpected inventory: %+v", got)
			}
			if tc.want == 2 {
				f := got.Findings[1]
				if f.Kind != architectureKind || f.ReviewID != extra.ID || f.SourceKey != "hosted-review:8:architecture:"+f.Fingerprint ||
					!strings.Contains(f.Detail, "queue example") {
					t.Fatalf("extra finding lost review identity: %+v", f)
				}
			}
		})
	}
}

func TestArchitectureHTMLScopeIgnoresQuotedAttributeExamples(t *testing.T) {
	for _, line := range []string{
		`<details><span title="Write </details> to finish">Example</span></details>`,
		`<details><span title='Write </details> to finish'>Example</span></details>`,
	} {
		got := architectureScopeTags(line)
		if len(got) != 2 || got[0] != (architectureScopeTag{name: "details"}) ||
			got[1] != (architectureScopeTag{name: "details", closing: true}) {
			t.Fatalf("example title should not create an additional scope tag: %#v", got)
		}
	}
}

func TestArchitectureOptionalParagraphEndOnlyClosesImmediateParent(t *testing.T) {
	for _, tc := range []struct {
		body string
		want bool
	}{
		{"<details>\n<div>\n<p>Ordinary explanation\n</div>\n</details>", true},
		{"<details>\n<div>\n<p>Ordinary explanation\n</details>", false},
	} {
		lines, _ := findingLines(tc.body)
		if _, _, valid := readArchitectureRows(tc.body, lines); valid != tc.want {
			t.Errorf("scope validity = %v, want %v for %q", valid, tc.want, tc.body)
		}
	}
}

func TestFindingVisibilityKeepsTextareaInertAndSummaryDelimitersScoped(t *testing.T) {
	body := "<textarea>\nOrdinary documentation\n</textarea>\nVisible notes\n" + architectureEnd
	for _, summary := range []bool{false, true} {
		lines, sound := scanFindingLines(body, summary)
		if !sound || len(lines) != 5 || !lines[0].hidden || !lines[1].hidden || !lines[2].hidden ||
			lines[3].hidden || lines[4].hidden == summary {
			t.Fatalf("summary=%v: unexpected visibility: %+v", summary, lines)
		}
	}
	if _, sound := findingLines("<textarea>\nOrdinary documentation"); sound {
		t.Fatal("unterminated textarea reported complete")
	}
}

func TestArchitectureDetailRetainsDocumentationMarkerNames(t *testing.T) {
	body := strings.Join([]string{"### Architecture review (1)", architectureStart, architectureFixtureBadge,
		"The cr-comment and actionable-architecture-row names belong in the glossary.", architectureEnd}, "\n")
	lines, sound := scanFindingLines(body, true)
	rows, _, valid := readArchitectureRows(body, lines)
	if !sound || !valid || len(rows) != 1 || !strings.Contains(rows[0].detail, "belong in the glossary") {
		t.Fatalf("ordinary documentation text was not retained: %+v", rows)
	}
}

func TestArchitectureScopeTreatsEscapedProseTagAsText(t *testing.T) {
	got := architectureScopeTags(`The guide prints \</details> as text, then closes the note.</details>`)
	if len(got) != 1 || got[0] != (architectureScopeTag{name: "details", closing: true}) {
		t.Fatalf("expected just the ordinary closing tag: %#v", got)
	}
}

func TestFindingVisibilityHandlesMultilineTextareaForSettingsNotes(t *testing.T) {
	body := "<textarea\n rows=\"4\">\nOrdinary settings notes.\n</textarea>\nVisible help."
	lines, sound := scanFindingLines(body, true)
	if !sound || len(lines) != 5 || lines[4].hidden || lines[4].text != "Visible help." {
		t.Fatalf("text after the notes field was not visible: %+v", lines)
	}
	for _, line := range lines[:4] {
		if !line.hidden {
			t.Fatalf("settings notes field was visible: %+v", line)
		}
	}
}
