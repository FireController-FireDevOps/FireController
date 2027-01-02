package reviewprovider

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// A finding whose layout the reader does not know imports as raw text, to be
// decided like any other. The hold always stays: only an agent who compared the
// import with the review can say that nothing is missing.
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
		"more listed than found": {map[string]string{inline: group("3", "New kind")}, want{}},
		"one found, one group unread": {map[string]string{location: "<div>In the tracker.</div>", inline: group("3", "New kind")},
			want{titles: []string{"Align the World runtime proof description."}, severity: "unknown", unlocated: true, fromReview: mark}},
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
			wantComplete := name != "more listed than found" || len(got.Findings) > 0
			if err != nil || got.Complete != wantComplete {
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
			if !strings.Contains(limits, HostedFindingsMissing) || strings.Contains(limits, HostedLayoutUnrecognised) != (len(tc.want.titles) > 0) {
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

// The hold goes only when the ordinary readers read everything. Raw text never
// lifts it, whatever the review's lists say, and no text lowers the severity of
// the list an item is in.
func TestHostedUnrecognisedNeverReleasesAMissingFinding(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-review-outside-only-162.md")
	if err != nil {
		t.Fatal(err)
	}
	const (
		first    = "18113c0e335a5e561303fa7f"
		second   = "a7110d88e9aee3c40503d902"
		location = "<code>cmd/fcd/main.go</code>, lines <code>254–261</code>"
		linked   = "aaaaaaaaaaaaaaaaaaaaaaaa"
	)
	badge := func(severity, style string) string {
		return "<sub><picture><img width=\"37\" height=\"16\" alt=\"" + severity + "\" src=\"https://storage.googleapis.com/coderabbit_public_assets/review-finding-badges-v1/" + style + "/x.svg\" /></picture></sub>"
	}
	listedInline := "<li><!-- actionable-inline:" + strings.Repeat("ab", 32) + " --><a href=\"https://github.com/o/r/blob/x/a.go#L9-L9\">Inline one.</a></li>"
	older := strings.Replace(string(raw), "### Outside the diff (2)", "## Actionable comments\n\n<details>\n<summary>"+badge("Minor", "no-dot-v2")+" 1</summary>\n<br>\n\n<dl><dd>\n<ol>\n"+listedInline+"\n</ol>\n</dd></dl>\n</details>\n\n### Outside the diff (2)", 1)
	unlocated := strings.Replace(older, location, "In the daemon", 1)
	current := func(items string, n int) string {
		return "<!-- coderabbit-ai-generated:v1 -->\n\n<!-- actionable-findings-layout:v1 -->\n\n## Review comments\n\n#### New section\n\n<details>\n<summary>&nbsp;&nbsp;" + badge("Critical", "compact-v1") + fmt.Sprintf(" · %d</summary>\n\n", n) + items + "\n\n</details>\n\n<!-- coderabbit-review-publication v1 publication=de8c8888-bbd1-4e68-80ce-12ca70ff3d08 attempt=5e10353b-84e6-4764-8cf6-70d5d9cb47eb batch=1/1 -->\n"
	}
	item := func(text string) string { return "<ol>\n<li><div>" + text + "</div></li>\n</ol>" }
	inline := "**<picture><img src=\"https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/amber-16.svg\" width=\"16\" height=\"16\" align=\"absmiddle\" alt=\"\"></picture> Minor** · **Functional Correctness** · **Low value**\n\n**Inline one.**\n\nText.\n\n<!-- cr-comment:v1:" + linked + " -->\n"
	odd := strings.Replace(item("<strong>One.</strong>"), "<li>", "<li class=\"new\">", 1)
	unreadable := "<p><strong>One.</strong></p>"

	for name, tc := range map[string]struct {
		body, inline string
		released     bool
		want         []string // Fingerprint or title, then severity.
	}{
		"older list, everything readable":      {older, inline, true, []string{linked + " low", first + " high", second + " high"}},
		"older list, one item unlocated":       {unlocated, inline, false, []string{linked + " low", first + " high", second + " high"}},
		"older list, one item without a mark":  {strings.Replace(unlocated, "<!-- cr-comment:v1:"+second+" -->", "", 1), inline, false, nil},
		"older list, one mark out of shape":    {strings.Replace(unlocated, second, "a7110d88", 1), inline, false, nil},
		"older list, one mark in a code block": {strings.Replace(unlocated, "<!-- cr-comment:v1:"+second+" -->", "```\n<!-- cr-comment:v1:"+second+" -->\n```", 1), inline, false, nil},
		"older list, unlisted extra mark":      {unlocated + "\n<!-- cr-comment:v1:bbbbbbbbbbbbbbbbbbbbbbbb -->\n", inline, false, nil},
		"text quotes a lower severity":         {current(item("<strong>Quoted badge.</strong> The page prints <strong>Trivial</strong> · by mistake."), 1), "", false, []string{"Quoted badge. high"}},
		"facts line states a lower severity":   {current(item("<strong>Quoted badge.</strong></div>\n<div>In a file · <strong>Trivial</strong> · <strong>Low value</strong>"), 1), "", false, []string{"Quoted badge. high"}},
		"one title inside another":             {current("<ol>\n<li><div><strong>Fix it.</strong></div></li>\n<li><div><strong>Fix it. And more.</strong></div></li>\n</ol>", 2), "", false, []string{"Fix it. high", "Fix it. And more. high"}},
		"fewer items than listed":              {current(item("<strong>One.</strong>"), 2), "", false, nil},
		"an unlisted finding inline":           {current(item("<strong>One.</strong>"), 1), inline, false, nil},
		"an unlisted finding, item unreadable": {current(unreadable, 1), inline, false, nil},
		"a remark inline, item unreadable":     {current(unreadable, 1), "Just a remark, no finding.", false, nil},
		"a remark inline, item readable":       {current(item("<strong>One.</strong>"), 1), "Just a remark, no finding.", false, nil},
		"only an item's prompt is a block":     {current("<p><strong>One.</strong></p>\n<p>It breaks.</p>\n<details>\n<summary>Prompt to fix issue</summary>\nFix it.\n</details>", 1), "", false, nil},
		"an item tag of another shape":         {current(odd, 1), "", false, []string{"One. high"}},
		"an unmarked item before a marked one": {current("<ol>\n<li><div><strong>One.</strong></div>\n<ul>\n<li>Nested.</li>\n</ul></li>\n<li><div><strong>Two.</strong></div>\n<!-- cr-comment:v1:"+first+" --></li>\n</ol>", 2), "", false, []string{"One. high", "Two. high"}},
		"a list with no known count":           {strings.Replace(current(item("<strong>One.</strong>"), 1), "#### New section", "#### Odd\n\n<details>\n<summary>"+badge("Major", "v9")+" (1)</summary>\n\n"+item("<strong>Two.</strong>")+"\n\n</details>\n\n#### New section", 1), "", false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := hostedReviewInventory(t, tc.body, tc.inline)
			held := hostedReviewHeld(got)
			if held == tc.released {
				t.Errorf("released=%v, want %v: %s %q", !held, tc.released, got.Reason, got.CoverageLimits)
			}
			found := map[string]bool{}
			for _, f := range got.Findings {
				found[f.Fingerprint+" "+f.Severity] = true
				found[strings.TrimPrefix(f.Title, HostedLayoutUnrecognised)+" "+f.Severity] = true
			}
			for _, want := range tc.want {
				if !found[want] {
					t.Errorf("no finding %q in %+v", want, got.Findings)
				}
			}
			if tc.want != nil && len(got.Findings) != len(tc.want) {
				t.Errorf("%d findings, want %d", len(got.Findings), len(tc.want))
			}
		})
	}
}

// hostedReviewInventory imports one review body, with at most one inline
// comment, as the service does: strictly, then leniently.
func hostedReviewInventory(t *testing.T, body, inline string) HostedFindingInventory {
	t.Helper()
	trigger := time.Date(2026, 12, 12, 15, 10, 53, 0, time.UTC)
	submitted, line := trigger.Add(14*time.Minute), int64(9)
	poster, bot := Author{ID: 5009589, Login: "p", Kind: "User"}, Author{ID: 136622811, Login: "coderabbitai[bot]", Kind: "Bot"}
	intent := HostedTriggerIntent{OperationID: "review_operation_d81434926c8541300789bcd2dd327bf0", AttemptID: "review_attempt_1bd721027dbb12912cbaf6d86ef721f6", HeadSHA: "0b524183c81692bf4c2fdb6750769199a5fb29ff"}
	request, err := HostedTriggerBody(intent)
	if err != nil {
		t.Fatal(err)
	}
	roots := []ReviewComment{}
	if inline != "" {
		roots = append(roots, ReviewComment{ID: 5, ReviewID: 6313653033, Path: "a.go", Side: "RIGHT", OriginalLine: &line, Line: &line, Body: inline, Author: bot, OriginalHeadSHA: intent.HeadSHA, HeadSHA: intent.HeadSHA, CreatedAt: submitted, UpdatedAt: submitted})
	}
	s := HostedPublicationSnapshot{Complete: true, ObservedAt: submitted.Add(time.Hour), ReviewComments: roots,
		IssueComments: []IssueComment{{ID: 1, Body: request, Author: poster, CreatedAt: trigger, UpdatedAt: trigger}},
		Reviews:       []HostedReview{{ID: 6313653033, Body: body, State: "commented", HeadSHA: intent.HeadSHA, Author: bot, SubmittedAt: submitted}}}
	got, err := ExtractHostedFindings(s, intent, poster, bot, trigger)
	if err != nil || !got.Complete {
		got, err = ExtractHostedFindingsLenient(s, intent, poster, bot, trigger)
	}
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Cases that once released the merge with a finding missing (second reader, 23
// Dec 2026): the raw text agreed with the lists, and something else was unread.
func TestHostedUnrecognisedHoldsWhateverElseIsUnread(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-review-outside-only-162.md")
	if err != nil {
		t.Fatal(err)
	}
	const section, sample = "### Outside the diff (2)", "aaaaaaaaaaaaaaaaaaaaaaaa"
	badge := func(severity, style string) string {
		return "<sub><picture><img alt=\"" + severity + "\" src=\"https://storage.googleapis.com/coderabbit_public_assets/" + style + "/x.svg\" /></picture></sub>"
	}
	inline := "**<picture><img src=\"https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/amber-16.svg\" width=\"16\" height=\"16\" align=\"absmiddle\" alt=\"\"></picture> Minor** · **Functional Correctness** · **Low value**\n\n**Inline one.**\n\nText.\n\n<!-- cr-comment:v1:" + sample + " -->\n"
	unlocated := strings.Replace(string(raw), "<code>cmd/fcd/main.go</code>, lines <code>254–261</code>", "In the daemon", 1)
	with := func(body, extra string) string { return strings.Replace(body, section, extra+section, 1) }
	list := "## Actionable comments\n\n<details>\n<summary>" + badge("Minor", "review-finding-badges-v1/no-dot-v2") + " 1</summary>\n<br>\n\n<dl><dd>\n<ol>\n<li><!-- actionable-inline:" + strings.Repeat("ab", 32) + " --><a href=\"https://github.com/o/r/blob/x/a.go#L9-L9\">Inline.</a></li>\n</ol>\n</dd></dl>\n</details>\n\n"
	items := "\n\n<ol>\n<li><div><strong>Tokens logged.</strong></div></li>\n</ol>\n\n</details>\n\n"
	critical := badge("Critical", "review-finding-badges-v1/v2")

	held := map[string]string{
		"plain list, no count":       with(unlocated, "### Security notes\n\n- **Critical:** tokens are logged.\n\n"),
		"plain summary":              with(unlocated, "<details>\n<summary>🔴 Critical · 1 finding</summary>"+items),
		"summary over two lines":     with(unlocated, "<details>\n<summary>\n"+critical+" · 1</summary>"+items),
		"badges moved":               with(unlocated, "<details>\n<summary>"+badge("Critical", "finding-badges-v1/v2")+" (1)</summary>"+items),
		"count in a code tag":        with(unlocated, "<details>\n<summary>&nbsp;&nbsp;"+critical+" · <code>1</code></summary>"+items),
		"badge heading, not summary": with(unlocated, "#### "+critical+" · 1\n\n<ol>\n<li><div><strong>Tokens logged.</strong></div></li>\n</ol>\n\n"),
		"details with a class":       with(unlocated, "<details class=\"x\"><summary>"+critical+" (1)</summary>"+items),
		"quoted section":             with(unlocated, "> <details>\n> <summary>"+critical+" (1)</summary>\n>\n> **Tokens logged.**\n>\n> </details>\n\n"),
	}
	row := "\n\n<!-- actionable-architecture-row:start -->\n\n" + badge("Critical", "review-finding-badges-v1/no-dot-v2") + " The trust boundary is gone.\n\n<!-- actionable-architecture-row:end -->\n\n"
	for _, heading := range []string{"### Architecture review", "### Architecture review: 1", "### Architecture review (1 finding)", "### 🏗️ Architecture review (1)", "## Architecture review (1)", "#### Architecture review (1)", "### Security architecture review — 1", ""} {
		held["architecture, rest readable, "+heading] = with(string(raw), heading+row)
		held["architecture, "+heading] = with(unlocated, heading+row)
	}
	for name, body := range held {
		t.Run(name, func(t *testing.T) {
			if got := hostedReviewInventory(t, body, ""); !hostedReviewHeld(got) {
				t.Errorf("released with %d findings", len(got.Findings))
			}
		})
	}
	for _, count := range []string{"2", "3"} {
		if got := hostedReviewInventory(t, with(unlocated, "**Actionable comments posted: "+count+"**\n\n"+list), inline); !hostedReviewHeld(got) {
			t.Errorf("released although CodeRabbit posted %s comments", count)
		}
	}

	// An item never takes the severity of the list above its own.
	for _, heading := range []string{
		"<summary>" + critical + " (1)</summary>", "<summary>" + critical + "</summary>", "<summary>🔴 Critical</summary>", "<summary>\n" + critical + "\n</summary>",
		"<summary>&nbsp;&nbsp;" + badge("🔴 Critical", "v9") + " · 1</summary>", "<summary>&nbsp;&nbsp;" + badge("Critical severity", "v9") + " · 1</summary>", "<summary>A new kind</summary>",
	} {
		got := hostedReviewInventory(t, with(string(raw), list+"<details>\n"+heading+"\n\n<ol>\n<li><div><strong>Tokens logged.</strong></div>\n<div>In the daemon.</div>\n<!-- cr-comment:v1:dddddddddddddddddddddddd --></li>\n</ol>\n\n</details>\n\n"), inline)
		found := false
		for _, f := range got.Findings {
			if strings.HasSuffix(f.Title, "Tokens logged.") {
				found = f.Severity == "high" || f.Severity == "unknown" && !strings.Contains(heading, "\"Critical") && !strings.Contains(heading, "🔴")
			}
		}
		if !found && !strings.Contains(heading, "\n") || !hostedReviewHeld(got) {
			t.Errorf("heading %q: %+v", heading, got.Findings)
		}
	}
}

func hostedReviewHeld(got HostedFindingInventory) bool {
	return !got.Complete || strings.Contains(strings.Join(got.CoverageLimits, "\n"), HostedFindingsMissing)
}

// Damage to real reviews never lets one go with fewer findings, or with raw text.
func TestHostedDamagedRecordingsStayHeld(t *testing.T) {
	const badge = `(?m)^<summary>&nbsp;&nbsp;<sub><picture>.*alt="%s".*</picture></sub>`
	for _, name := range []string{"compact-additional", "shared-root", "next-second-roots", "late-stamped-roots"} {
		raw, err := os.ReadFile("testdata/coderabbit-hosted-" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		read := func(old, new string) (HostedFindingInventory, bool) {
			var c realHostedCapture
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal(err)
			}
			changed := false
			for i := range c.Snapshot.Reviews {
				body := &c.Snapshot.Reviews[i].Body
				next := regexp.MustCompile(old).ReplaceAllString(*body, new)
				changed, *body = changed || next != *body, next
			}
			got, err := ExtractHostedFindings(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
			if err != nil || !got.Complete {
				got, err = ExtractHostedFindingsLenient(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
			}
			if err != nil {
				t.Fatal(err)
			}
			return got, changed
		}
		whole, _ := read(`$^`, "")
		damaged := 0
		for _, edit := range [][2]string{
			{`#### Architecture Findings`, `#### Security Architecture`},
			{fmt.Sprintf(badge, "(?:Trivial|Minor)") + ` · [0-9]+</summary>`, `<summary>&nbsp;&nbsp;🔵 Trivial</summary>`},
			{fmt.Sprintf(badge, "Trivial") + ` · `, `<summary>&nbsp;&nbsp;🔵 Trivial · `},
			{`actionable-architecture-row`, `architecture-item`},
			{fmt.Sprintf(badge, "Additional comments") + ` · `, `<summary>&nbsp;&nbsp;Additional comments · `},
			{`(?m)^<div><code>[^<]+</code>, lines? <code>[^<]+</code> · `, `<div>Somewhere · `},
			{`<!-- cr-comment:v1:[a-f0-9]+ -->`, ``},
			{`cr-comment:v1:`, `cr-comment:v2:`},
			{`cr-comment:v1:`, `cr-finding:v2:`},
		} {
			got, changed := read(edit[0], edit[1])
			if !changed {
				continue
			}
			damaged++
			isRaw := slices.ContainsFunc(got.Findings, func(f HostedFinding) bool { return f.Kind == HostedUnrecognisedKind })
			if (len(got.Findings) < len(whole.Findings) || isRaw) && !hostedReviewHeld(got) {
				t.Errorf("%s, %s: released with %d of %d findings", name, edit[0], len(got.Findings), len(whole.Findings))
			}
		}
		if damaged == 0 && name == "compact-additional" {
			t.Error("no edit changed", name)
		}
	}
}

// A list whose end the reader misses never lowers the next section's items:
// any higher severity stated between the list's heading and an item counts.
func TestHostedUnrecognisedKeepsTheHigherSeverity(t *testing.T) {
	raw, err := os.ReadFile("testdata/coderabbit-review-outside-only-162.md")
	if err != nil {
		t.Fatal(err)
	}
	badge := func(severity string) string {
		return `<sub><picture><img alt="` + severity + `" src="x.svg" /></picture></sub>`
	}
	item := func(title, mark string) string {
		return "<ol>\n<li><div><strong>" + title + "</strong></div>\n<div>In the daemon.</div>\n<!-- cr-comment:v1:" + strings.Repeat(mark, 24) + " --></li>\n</ol>\n\n"
	}
	block := func(summary, text string) string {
		return "<details>\n<summary>" + summary + "</summary>\n\n" + text + "</details>\n\n"
	}
	open := "### Minor issues (1)\n\n" + item("First.", "a")
	group := "&nbsp;&nbsp;" + badge("Minor") + " · 1"
	for name, tc := range map[string]struct{ section, second, third string }{
		"plain summary":      {open + block("🔴 Critical", item("Second.", "b")+item("Third.", "c")), "high", "high"},
		"badge summary":      {open + block(badge("Critical")+" (2)", item("Second.", "b")+item("Third.", "c")), "high", "high"},
		"quoted section":     {open + "> **Critical**\n>\n> **Second.**\n>\n> <!-- cr-comment:v1:" + strings.Repeat("b", 24) + " -->\n\n" + item("Third.", "c"), "high", "high"},
		"badge line":         {open + badge("Critical") + " · 2\n\n" + item("Second.", "b") + item("Third.", "c"), "high", "high"},
		"unclosed group":     {strings.Replace(block(group, item("First.", "a")), "</details>\n", "", 1) + block(badge("Critical")+" (2)", item("Second.", "b")+item("Third.", "c")), "high", "high"},
		"item's own badge":   {open + block(badge("Critical")+" <strong>Second.</strong>", "<div>Text.</div>\n<!-- cr-comment:v1:"+strings.Repeat("b", 24)+" -->\n") + item("Third.", "c"), "high", "low"},
		"a lower one, later": {strings.Replace(open, "Minor", "Major", 1) + block(badge("Trivial")+" (2)", item("Second.", "b")+item("Third.", "c")), "high", "high"},
	} {
		t.Run(name, func(t *testing.T) {
			body := strings.Replace(string(raw), "### Outside the diff (2)", tc.section+"### Outside the diff (2)", 1)
			got := hostedReviewInventory(t, body, "**Minor** · **Functional Correctness**\n\n**Inline one.**\n\nText.\n\n<!-- cr-comment:v1:"+strings.Repeat("e", 24)+" -->\n")
			severities := map[string]string{}
			for _, f := range got.Findings {
				severities[f.Fingerprint] = f.Severity
			}
			if second, third := severities[strings.Repeat("b", 24)], severities[strings.Repeat("c", 24)]; second != tc.second || third != tc.third || !hostedReviewHeld(got) {
				t.Errorf("second %q, third %q, held %v", second, third, hostedReviewHeld(got))
			}
		})
	}
}

// The warning that holds the merge survives a review with too many others.
func TestHostedFindingsMissingWarningIsNeverLeftOut(t *testing.T) {
	hold := "Something is unread. " + HostedFindingsMissing
	for at := range 20 {
		d := findingDecoder{inventory: &HostedFindingInventory{}}
		for i := range 20 {
			if i == at {
				d.addCoverageLimit(hold)
			}
			d.addCoverageLimit(fmt.Sprint("other ", i))
		}
		if limits := d.inventory.CoverageLimits; len(limits) != 16 || !slices.Contains(limits, hold) || !slices.Contains(limits, hostedCoverageMore) {
			t.Error("after", at, "others:", limits)
		}
	}
}

func BenchmarkHostedRawTitle(b *testing.B) {
	raw := rawFinding{text: strings.Repeat("The file was written twice.\n", 1000), review: 1, severity: "minor"}
	b.ReportAllocs()
	for b.Loop() {
		d := findingDecoder{inventory: &HostedFindingInventory{Complete: true}, seen: map[string]bool{}}
		if !d.recordRaw(raw) {
			b.Fatal(d.inventory.Reason)
		}
	}
}

func TestRawItemsKeepSiblingTextSeparate(t *testing.T) {
	body := "<li>First observation</li><li>Second observation</li>"
	lines, ok := findingLines(body)
	if !ok {
		t.Fatal("fixture was unreadable")
	}
	got := rawItems(body, lines, 0, len(lines))
	want := []string{"<li>First observation</li>", "<li>Second observation</li>"}
	if !slices.Equal(got, want) {
		t.Fatalf("siblings not retained separately: %q", got)
	}
}

func TestRawItemsRefuseSharedMultilineBoundary(t *testing.T) {
	body := "<li>First observation\n</li><li>Second observation\n</li>"
	lines, ok := findingLines(body)
	if !ok {
		t.Fatal("fixture was unreadable")
	}
	if got := rawItems(body, lines, 0, len(lines)); got != nil {
		t.Fatalf("inexact sibling boundaries retained: %q", got)
	}
}

func TestRawFindingIdentityUsesRetainedDetail(t *testing.T) {
	d := findingDecoder{inventory: &HostedFindingInventory{Findings: []HostedFinding{
		{ReviewID: 1, Title: "Observation", Detail: "<li>Observation: first paragraph.</li>"},
	}}}
	if !d.holdsText(1, "<li>Observation: first paragraph.</li>") {
		t.Fatal("identical source was not recognized")
	}
	if d.holdsText(1, "<li>Observation: second paragraph.</li>") {
		t.Fatal("different source was treated as identical")
	}
}

func TestRawItemsKeepOrdinarySiblingWrappersSeparate(t *testing.T) {
	body := "<ul><li>First observation</li> <li>Second observation</li></ul>"
	lines, ok := findingLines(body)
	if !ok {
		t.Fatal("fixture was unreadable")
	}
	want := []string{"<li>First observation</li>", "<li>Second observation</li>"}
	if got := rawItems(body, lines, 0, len(lines)); !slices.Equal(got, want) {
		t.Fatalf("ordinary siblings not retained: %q", got)
	}
}
