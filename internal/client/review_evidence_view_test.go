package client

import (
	"fmt"
	"strings"
	"testing"
)

func TestViewReviewEvidencePagesAndCompacts(t *testing.T) {
	hosted := "<!-- coderabbit-ai-generated:v1 -->\n\n**<picture><img src=\"x.svg\"></picture> Minor**\n\n**Use the retained mapping.**\n\nRead the mapping without the lock.\n\n<!-- ai-agent-prompt:start -->\n\n<details>\n<summary>Prompt to fix issue</summary>\nUpdate the lookup.\n</details>\n\n<!-- ai-agent-prompt:end -->\n\n<!-- fingerprinting:phantom -->"
	e := ReviewEvidence{ID: "review_evidence_x", Capture: ReviewEvidenceCapture{ReviewedFiles: []string{"a.go", "b.go"}}}
	for i := range 5 {
		e.Capture.Findings = append(e.Capture.Findings, ReviewEvidenceFinding{Finding: int64(i), Title: "t", Detail: hosted})
	}
	page := ViewReviewEvidence(e, ReviewEvidenceViewOptions{FindingFrom: 1, FindingLimit: 2, Compact: true})
	if len(page.Capture.Findings) != 2 || page.Capture.Findings[0].Finding != 1 || page.View.FindingsTotal != 5 || page.View.NextFindingFrom == nil || *page.View.NextFindingFrom != 3 || page.View.ReviewedFilesTotal != 2 || len(page.Capture.ReviewedFiles) != 0 {
		t.Fatalf("page = %+v", page.View)
	}
	got := page.Capture.Findings[0].Detail
	if got != "**Minor**\n\n**Use the retained mapping.**\n\nRead the mapping without the lock." {
		t.Fatalf("compact detail = %q", got)
	}
	if e.Capture.Findings[1].Detail != hosted || len(e.Capture.ReviewedFiles) != 2 {
		t.Fatal("view changed the stored evidence")
	}
	last := ViewReviewEvidence(e, ReviewEvidenceViewOptions{FindingFrom: 3})
	if len(last.Capture.Findings) != 2 || last.View.NextFindingFrom != nil || last.Capture.Findings[1].Detail != hosted || !strings.Contains(last.View.Note, "stored zero-based") {
		t.Fatalf("tail page = %+v", last.View)
	}
	if past := ViewReviewEvidence(e, ReviewEvidenceViewOptions{FindingFrom: 9}); len(past.Capture.Findings) != 0 || past.View.FindingFrom != 5 {
		t.Fatalf("past end = %+v", past.View)
	}
}

func TestCompactFindingDetailUnwrapsHTMLListItem(t *testing.T) {
	// Synthetic fixture with the provider's supported HTML list-item shape.
	stored := `<li><div><strong>Explain the sample widget's fallback.</strong></div>
<div><code>docs/example-widget.md</code>, lines <code>12</code> · <strong>Functional Correctness</strong> · <strong>Minor</strong> · <strong>Low value</strong></div>
<div>Without <code>FIXTURE_WIDGET_MODE</code>, the sample uses its default path. If a fixture setting disables the default path, the example result may differ.</div>
<div>Document the fixture's expected option, for example an explicit mode setting. The observed result depends on the generator&apos;s configuration.</div>
<!-- synthetic-fixture-decoration --></li>`
	want := "**Explain the sample widget's fallback.**\n\n" +
		"`docs/example-widget.md`, lines `12` · **Functional Correctness** · **Minor** · **Low value**\n\n" +
		"Without `FIXTURE_WIDGET_MODE`, the sample uses its default path. If a fixture setting disables the default path, the example result may differ.\n\n" +
		"Document the fixture's expected option, for example an explicit mode setting. The observed result depends on the generator's configuration."
	if got := CompactFindingDetail(stored); got != want {
		t.Fatalf("compact detail = %q", got)
	}
	quoted := "<li><div>Render <code>&lt;div&gt;</code> here.</div>\n<pre><code class=\"language-diff\">-&lt;li&gt;old&lt;/li&gt;\n+ a &amp;&amp; b\n</code></pre>\n</li>"
	if got := CompactFindingDetail(quoted); got != "Render `<div>` here.\n\n```diff\n-<li>old</li>\n+ a && b\n```" {
		t.Fatalf("quoted HTML = %q", got)
	}
	nested := "<li><div>Steps:</div>\n<ol>\n<li>One\n<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n</li>\n<li>Two</li>\n</ol>\n<div>End</div></li>"
	if got := CompactFindingDetail(nested); got != "Steps:\n\n1. One\n   - a\n   - b\n2. Two\n\nEnd" {
		t.Fatalf("nested HTML lists = %q", got)
	}
	list := "<li><div>Trigger:</div>\n<ul><li><code>a</code></li>\n<li>b</li></ul>\n<hr>\n<details>\n<summary>Step by step</summary><ol>\n<li>Resolve <code>job:&lt;id&gt;</code>.</li>\n<li><strong>Reject.</strong></li>\n</ol>\n<div>Expected</div>\n</details></li>"
	if got := CompactFindingDetail(list); got != "Trigger:\n\n- `a`\n- b\n\nStep by step\n\n1. Resolve `job:<id>`.\n2. **Reject.**\n\nExpected" {
		t.Fatalf("HTML lists = %q", got)
	}
	if plain := "Wrap it in <div>one</div> &amp; <li>two</li>."; CompactFindingDetail(plain) != plain {
		t.Fatal("ordinary text changed")
	}
}

func TestCompactFindingDetailPreservesQuotedCode(t *testing.T) {
	code := "<!-- quoted -->\n\n\n<picture>quoted icon</picture>\n<!-- ai-agent-prompt:start -->example<!-- ai-agent-prompt:end -->"
	for _, fence := range []string{"```", "````", "~~~~"} {
		t.Run(fence, func(t *testing.T) {
			quoted := fence + "text\n" + code + "\n" + fence
			input := "<!-- decoration -->\n\n**Finding**\n\n" + quoted + "\n\n<!-- fingerprint -->"
			want := "**Finding**\n\n" + quoted
			if got := CompactFindingDetail(input); got != want {
				t.Fatalf("compact detail = %q, want %q", got, want)
			}
		})
	}
	inline := "``a ` <!-- quoted --> <picture>literal</picture>``"
	input := "<!-- decoration --> **Finding** " + inline + "\n\n\n<!-- metadata -->"
	if got := CompactFindingDetail(input); got != "**Finding** "+inline {
		t.Fatalf("inline detail = %q", got)
	}
	nested := "   ````text\n   ```\n   " + code + "\n   ```\n   `````"
	if got := CompactFindingDetail(nested + "\n<!-- decoration -->"); got != nested {
		t.Fatalf("nested or indented fence = %q", got)
	}
	prompt := "<!-- ai-agent-prompt:start -->\n```text\n<!-- prompt example -->\n```\n<!-- ai-agent-prompt:end -->"
	if got := CompactFindingDetail("Finding\n\n" + prompt + "\n\n" + inline); got != "Finding\n\n"+inline {
		t.Fatalf("actual agent prompt not removed: %q", got)
	}
	html := "<li><div>Finding " + inline + "</div>\n<pre><code class=\"language-text\">" + code + "\n</code></pre>\n<!-- metadata --></li>"
	want := "Finding " + inline + "\n\n```text\n" + code + "\n```"
	if got := CompactFindingDetail(html); got != want {
		t.Fatalf("HTML detail = %q, want %q", got, want)
	}
}

func TestCompactFindingDetailLongBacktickFence(t *testing.T) {
	body := "before " + strings.Repeat("`", 32768) + "\nafter"
	input := "<li><div>Finding</div><pre><code>" + body + "</code></pre></li>"
	fence := strings.Repeat("`", 32769)
	want := "Finding\n\n" + fence + "\n" + body + "\n" + fence
	if got := CompactFindingDetail(input); got != want {
		t.Fatalf("incorrect long fence: got %d bytes, want %d", len(got), len(want))
	}
}

func TestCompactFindingDetailLongBacktickFenceAllocations(t *testing.T) {
	input := "<li><div>Finding</div><pre><code>" + strings.Repeat("`", 4096) + "</code></pre></li>"
	// The previous loop allocated once per extra backtick. Allow ample room
	// for the rest of compact rendering, without relying on wall-clock timing.
	if got := testing.AllocsPerRun(1, func() { _ = CompactFindingDetail(input) }); got > 512 {
		t.Fatalf("long fence took %.0f allocations, want at most 512", got)
	}
}

func BenchmarkCompactFindingDetailLongBacktickFence(b *testing.B) {
	input := "<li><div>Finding</div><pre><code>" + strings.Repeat("`", 32768) + "</code></pre></li>"
	b.ReportAllocs()
	for b.Loop() {
		_ = CompactFindingDetail(input)
	}
}

func TestCompactFindingDetailIncompleteCodeTag(t *testing.T) {
	// A truncated HTML finding can end partway through an inline example.
	got := CompactFindingDetail("<li><div>Check <code>example")
	if got != "Check \x60example" {
		t.Fatalf("truncated finding lost its text: %q", got)
	}
}

func TestCompactFindingDetailPreservesIndentedCode(t *testing.T) {
	for _, indent := range []string{"    ", "\t", "  \t"} {
		block := indent + "<!-- keep this literal comment -->\n" + indent + "const n = 1;\n\n\n" + indent + "<picture>literal</picture>"
		for _, prefix := range []string{"", "Example:\n\n"} {
			want := prefix + block
			if got := CompactFindingDetail(want + "\n\n<!-- decoration -->"); got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		}
	}
	crlf := "Example:\r\n\r\n    <!-- keep -->\r\n    body"
	if got := CompactFindingDetail(crlf + "\r\n<!-- metadata -->"); got != crlf {
		t.Fatalf("CRLF example = %q", got)
	}
	if got := CompactFindingDetail("Prose\n    <!-- decoration -->\n\n   <!-- decoration -->"); got != "Prose" {
		t.Fatalf("retained non-code decoration: %q", got)
	}
}

func TestCompactFindingDetailDistinguishesListLayoutFromCode(t *testing.T) {
	decoration := "\n\n    <!-- metadata -->\n    <picture>icon</picture>\n"
	for _, input := range []string{
		"<li><div>Finding</div>" + decoration + "<div>End</div></li>",
		"- Finding" + decoration + "\nEnd",
		"1. Finding\n   Continued" + decoration + "\nEnd",
	} {
		got := CompactFindingDetail(input)
		if strings.Contains(got, "metadata") || strings.Contains(got, "icon") || !strings.Contains(got, "Finding") || !strings.Contains(got, "End") {
			t.Fatalf("list layout = %q", got)
		}
	}
	for _, item := range []string{"- ", "1. "} {
		want := item + "Example:\n\n" + strings.Repeat(" ", len(item)+4) + "<!-- literal -->"
		if got := CompactFindingDetail(want); got != want {
			t.Fatalf("list code = %q, want %q", got, want)
		}
	}
}

func TestCompactFindingDetailPreservesListFences(t *testing.T) {
	for _, marker := range []string{"- ", "1. ", "   - ", "- - ", "1. + 2) "} {
		indent := strings.Repeat(" ", len(marker))
		for _, fence := range []string{"~~~", "```"} {
			want := "Finding:\n\n" + marker + fence + "text\n" + indent + "<!-- literal -->\n" + indent + fence + "\n"
			if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != strings.TrimSuffix(want, "\n") {
				t.Fatalf("list fence = %q, want %q", got, want)
			}
		}
	}
	want := "- Example:\n  ~~~\n  <!-- literal -->\n  ~~~"
	if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
		t.Fatalf("continuation fence = %q", got)
	}
	want = "- ~~~\n  <!-- literal -->"
	if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
		t.Fatalf("outdented decoration after open list fence = %q", got)
	}
	want = "1. Example:\n   - ~~~\n     <!-- literal -->\n     ~~~\n   - Next"
	if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
		t.Fatalf("nested list fence = %q", got)
	}
	if got := CompactFindingDetail("- Prose ~~~\n<!-- decoration -->"); got != "- Prose ~~~" {
		t.Fatalf("ordinary prose = %q", got)
	}
}

func TestCompactFindingDetailKeepsHTMLListParagraphs(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"<li><div>Steps</div><ol><li><div>First</div></li></ol></li>", "Steps\n\n1. First"},
		{"<li><div>Steps</div><ol><li><div>First</div><div>More</div></li><li><div>Second</div></li></ol></li>", "Steps\n\n1. First\n\n   More\n\n2. Second"},
		{"<li><div>Steps</div><ul><li><div>First</div><ol><li><div>Nested</div><div>More</div></li></ol><div>Last</div></li></ul></li>", "Steps\n\n- First\n\n  1. Nested\n\n     More\n\n  Last"},
		{"<li><div>Steps</div><ul><li>First<div>More</div></li></ul></li>", "Steps\n\n- First\n\n  More"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Fatalf("list paragraphs = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailPreservesBlockQuoteFences(t *testing.T) {
	for _, tc := range []string{
		"> ~~~html\n> <!-- keep -->\n> ~~~",
		"> ````html\n> <!-- keep -->\n> ```\n> `````",
		"> > ~~~\n> > <picture>keep</picture>\n> > ~~~",
		"> - ~~~\n>   <!-- keep -->\n>   ~~~",
		"> ~~~\n> <!-- keep -->", // The unclosed fence ends with the quote.
	} {
		if got := CompactFindingDetail(tc + "\n<!-- metadata -->"); got != tc {
			t.Fatalf("quote fence = %q, want %q", got, tc)
		}
	}
	want := "> ~~~\n> <!-- keep -->\n> ~~~\n> "
	got := CompactFindingDetail(want + "<!-- decoration -->\n\nEnd")
	if strings.Contains(got, "decoration") || !strings.Contains(got, "<!-- keep -->") || !strings.HasSuffix(got, "End") {
		t.Fatalf("decoration outside quote fence = %q", got)
	}
	if got := CompactFindingDetail("> Prose ~~~\n> <!-- metadata -->\nEnd"); strings.Contains(got, "metadata") {
		t.Fatalf("ordinary quote = %q", got)
	}
}

func TestCompactFindingDetailEscapesHTMLLinks(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"<a href=\"/docs/a)b\">guide</a>", "[guide](/docs/a\\)b)"},
		{"<a href=\"https://example.test/a(b)?x=1&amp;y=2\">[guide &amp; more]</a>", "[\\[guide \\& more\\]](https://example.test/a\\(b\\)?x=1\\&y=2)"},
		{"<a href=\"/docs/a&#32;b\">guide</a>", "[guide](/docs/a%20b)"},
		{"<a href=\"/docs/a?x=a&#32;b\">guide</a>", "[guide](/docs/a?x=a%20b)"},
		{"<a href=\"/docs/a\">a &#91; &#42; &lt;script&gt;</a>", "[a \\[ \\* \\<script\\>](/docs/a)"},
		{"<a href=\"javascript&#58;alert(1)\">guide</a>", "guide (javascript:alert(1))"},
		{"<a href=\"/docs/a\">guide</a>", "[guide](/docs/a)"},
	} {
		if got := CompactFindingDetail("<li><div>" + tc.input + "</div></li>"); got != tc.want {
			t.Fatalf("converted link = %q, want %q", got, tc.want)
		}
	}
}

func TestViewReviewEvidenceClampsPageBeforeAddition(t *testing.T) {
	var e ReviewEvidence
	e.Capture.Findings = []ReviewEvidenceFinding{{Finding: 0}, {Finding: 1}, {Finding: 2}}
	maxInt := int(^uint(0) >> 1)
	for _, tc := range []struct{ from, limit, start, count int }{
		{-1, 1, 0, 1}, {1, maxInt, 1, 2}, {maxInt, maxInt, 3, 0}, {-maxInt, 0, 0, 3},
	} {
		t.Run(fmt.Sprint(tc.from, "/", tc.limit), func(t *testing.T) {
			page := ViewReviewEvidence(e, ReviewEvidenceViewOptions{FindingFrom: tc.from, FindingLimit: tc.limit})
			if page.View.FindingFrom != tc.start || len(page.Capture.Findings) != tc.count {
				t.Fatal(page.View)
			}
			for i, f := range page.Capture.Findings {
				if f.Finding != int64(tc.start+i) {
					t.Fatal(f.Finding)
				}
			}
			next := page.View.NextFindingFrom
			if end := tc.start + tc.count; (next != nil) != (end < 3) || next != nil && *next != end {
				t.Fatalf("wrong continuation for %+v", page.View)
			}
		})
	}
}

func TestCompactFindingDetailIndentedBlockBoundaries(t *testing.T) {
	for _, want := range []string{
		"# Example\n    <!-- keep -->",
		"Example\r\n===\r\n    <!-- keep -->",
		"~~~\ncode\n~~~\n    <!-- keep -->",
		"-     <!-- keep -->\n      <picture>code</picture>",
		"12.     <!-- keep -->\n\n        <!-- also keep -->",
		">     <!-- keep -->\n>\n>     <picture>code</picture>",
		"> >     <!-- keep -->",
		"> -     <!-- keep -->\n>       <!-- also keep -->",
		"> ## Example\n>     <!-- keep -->",
		"> Prose\n>\n>     <!-- keep -->",
	} {
		if got := CompactFindingDetail(want + "\n<!-- metadata -->"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for _, input := range []string{
		"#No heading\n    <!-- decoration -->",
		"Prose\n    <!-- decoration -->",
		"-    <!-- decoration -->",
		"> Prose\n>     <!-- decoration -->",
		">     <!-- keep -->\n> <!-- decoration -->",
		"-     <!-- keep -->\n  <!-- decoration -->",
		"12.     <!-- keep -->\n\n       <!-- decoration -->",
	} {
		if got := CompactFindingDetail(input); strings.Contains(got, "decoration") {
			t.Errorf("kept decoration in %q", got)
		}
	}
}

func TestCompactFindingDetailPreservesDeepListFences(t *testing.T) {
	for _, want := range []string{
		"- Parent\n  - Child\n    - ~~~html\n      <!-- keep -->\n      ~~~",
		"1. Parent\n   2. Child\n      - ```\n        <!-- keep -->\n        ```",
		"- Parent\n  - Child\n    - Deep\n      - More\n    - ~~~\n      <!-- keep -->\n      ~~~",
		"> - Parent\n>   - Child\n>     - ~~~\n>       <!-- keep -->\n>       ~~~",
		"- Parent\n  - Child\n    - ~~~\n      <!-- keep -->",
	} {
		if got := CompactFindingDetail(want + "\n<!-- metadata -->"); got != want {
			t.Errorf("deep list fence = %q, want %q", got, want)
		}
	}
	want := "- Parent\n  - Child\n    - ~~~\n      <!-- keep -->\n      ~~~\n  - Sibling"
	if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
		t.Errorf("ancestor sibling = %q, want %q", got, want)
	}
	for _, input := range []string{
		"Prose\n    - ~~~\n    <!-- decoration -->",
		"- Parent\n  - Child\n    - Leaf\n  - Sibling\n\n    <!-- decoration -->\nEnd",
	} {
		if got := CompactFindingDetail(input); strings.Contains(got, "decoration") {
			t.Errorf("ordinary decoration retained = %q", got)
		}
	}
}

func TestCompactFindingDetailKeepsHTMLListCode(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"<li><div>Steps</div><ol><li><div>Run:</div><pre><code>example</code></pre><div>Continue.</div></li></ol></li>", "Steps\n\n1. Run:\n\n   ```\n   example\n   ```\n\n   Continue."},
		{"<li><div>Steps</div><ul><li>Parent<ol><li><div>Run:</div><pre><code class=\"language-html\">&lt;!-- keep --&gt;\n\n&lt;picture&gt;literal&lt;/picture&gt;</code></pre><div>Continue.</div></li></ol></li></ul></li>", "Steps\n\n- Parent\n  1. Run:\n\n     ```html\n     <!-- keep -->\n     \n     <picture>literal</picture>\n     ```\n\n     Continue."},
		{"<li><div>Steps</div><ul><li><pre><code>example</code></pre></li></ul></li>", "Steps\n\n- ```\n  example\n  ```"},
		{"<li><div>Steps</div><pre><code>example</code></pre></li>", "Steps\n\n```\nexample\n```"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("HTML list code = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailUnsafeJoinedInlineCode(t *testing.T) {
	for _, input := range []string{
		"<li><div>Path C:\\<code>dir</code></div></li>",
		"<li><div>`a`<code>b</code></div></li>",
		"<li><div><code>a</code>`b`</div></li>",
		"`a`<!-- metadata -->`b`",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("unsafe inline code: got %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"<li><div>Path C:\\\\<code>dir</code></div></li>", "Path C:\\\\\\\\`dir`"},
		{"<li><div>`a` <code>b</code></div></li>", "`a` `b`"},
		{"<li><div><code>a</code> and `b`</div></li>", "`a` and `b`"},
		{"`a`<!-- metadata --> `b`", "`a` `b`"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("safe inline code: got %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailAmbiguousHTMLItemContinuation(t *testing.T) {
	for _, input := range []string{
		"<li><div>Steps</div><ul><li><div>First</div>More</li></ul></li>",
		"<li><div>Steps</div><ul><li>A<ul><li>b</li></ul>tail</li></ul></li>",
		"<li><div>Steps</div><ul><li><pre><code>a</code></pre>tail</li></ul></li>",
		"<li><div>Steps</div><ul><li><div>First</div><code>More</code></li></ul></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("ambiguous continuation: got %q, want original %q", got, input)
		}
	}
}

func TestCompactFindingDetailPreservesLiteralEmphasisPunctuation(t *testing.T) {
	for _, input := range []string{
		"<li><div><em>_</em></div></li>",
		"<li><div><strong>*</strong></div></li>",
		"<li><div><strong>Literal *word* punctuation.</strong></div></li>",
		"<li><div><em>Literal _word_ punctuation.</em></div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("ambiguous emphasis: got %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"<li><div><strong>ordinary text</strong> and <em>ordinary text</em></div></li>", "**ordinary text** and _ordinary text_"},
		{"<li><div><strong>Code <code>*</code></strong> and <em>&#95;</em></div></li>", "**Code `*`** and _&#95;_"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("safe emphasis: got %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailStandaloneCommentBoundary(t *testing.T) {
	for _, tc := range []struct {
		input, want string
		ambiguous   bool
	}{
		{"Unmatched `tick\n<!-- metadata -->\nUse `<!-- literal -->`.", "Unmatched `tick\n\nUse `<!-- literal -->`.", true},
		{"Unmatched `tick\n<!-- metadata -->\nUse `prefix <!-- literal --> suffix`.", "Unmatched `tick\n\nUse `prefix <!-- literal --> suffix`.", true},
		{"Unmatched `tick\n\n<!-- metadata -->\nUse `<!-- literal -->`.", "Unmatched `tick\n\nUse `<!-- literal -->`.", false},
		{"Unmatched `tick\n<!-- metadata\n`inside comment` -->\nUse `<!-- literal -->`.", "Unmatched `tick\n\nUse `<!-- literal -->`.", true},
		{"Use `inline <!-- literal -->` here. <!-- metadata -->", "Use `inline <!-- literal -->` here.", false},
	} {
		// Original fallback is also appropriate if removing the boundary
		// would make the previously distinct spans ambiguous.
		if got := CompactFindingDetail(tc.input); got != tc.want && (!tc.ambiguous || got != tc.input) {
			t.Errorf("comment boundary: got %q, want %q or safe fallback", got, tc.want)
		}
	}
}

func TestCompactFindingDetailPreservesNonASCIICodePadding(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"<li><div><code> &#160; </code></div></li>", "`  \u00a0  `"},
		{"<li><div><code> &#8195; </code></div></li>", "`  \u2003  `"},
		{"<li><div><code>   </code></div></li>", "`   `"},
		{"<li><div><code> a </code></div></li>", "`  a  `"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("code padding: got %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailRetainsUnsupportedHTMLListContainers(t *testing.T) {
	for _, input := range []string{
		"<li><div>Steps</div><ol start=\"3\"><li>Third</li></ol></li>",
		"<!-- decoration -->\n<li><div>Steps</div><ul class=\"steps\"><li>First</li></ul></li>",
		"<li><div>Steps</div><ol><li value=\"3\">Third</li></ol></li>",
		"<li><div>Steps</div><OL><li>First</li></ol></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("unsupported HTML list: got %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"<li><div>Steps</div><ol><li>First</li></ol></li>", "Steps\n\n1. First"},
		{"<li><div>Example <code>&lt;ol start=\"3\"&gt;</code></div></li>", "Example `<ol start=\"3\">`"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("supported HTML: got %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailQuoteTabLayouts(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{">\t  <!-- literal -->\n<!-- decoration -->", ">\t  <!-- literal -->"},
		{">\tProse\n<!-- decoration -->", ">\tProse"},
		{"> Prose\n<!-- decoration -->", "> Prose"},
		{">\t\t<!-- literal -->\n<!-- decoration -->", ">\t\t<!-- literal -->"},
		// Only two columns are left after the inner quote: a comment, not code.
		{"> >\t  <!-- comment -->\n<!-- decoration -->", "> >"},
		{"> >\t    <!-- literal -->\n<!-- decoration -->", "> >\t    <!-- literal -->"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("quote tab layout: got %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailRetainsUnsupportedConvertedWrappers(t *testing.T) {
	for _, input := range []string{
		"<li><div>Title</div><div class=\"note\">Explanation</div></li>",
		"<!-- decoration -->\n<li><div>Title</div><details open><summary>More</summary>Explanation</details></li>",
		"<li><div>Title</div><details><summary class=\"note\">More</summary>Explanation</details></li>",
		"<li><div><strong class=\"note\">Explanation</strong></div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("unsupported wrapper: got %q, want original %q", got, input)
		}
	}
}

func TestCompactFindingDetailRetainsUnsafeEmphasisBoundaries(t *testing.T) {
	for _, input := range []string{
		"<li><div><em> text </em></div></li>",
		"<li><div><strong> text</strong></div></li>",
		"<li><div><em>text </em></div></li>",
		"<li><div>a<em>word</em>z</div></li>",
		"<li><div><em>word</em>z</div></li>",
		"<li><div><strong><div>word</div></strong></div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("unsafe emphasis boundary: got %q, want original %q", got, input)
		}
	}
	if got := CompactFindingDetail("<li><div>(<em>word</em>) and <strong>more</strong>.</div></li>"); got != "(_word_) and **more**." {
		t.Errorf("ordinary emphasis = %q", got)
	}
}

func TestCompactFindingDetailRetainsFollowingInlineCodeDelimiter(t *testing.T) {
	input := "<li><div>Use <code>a</code>` in text.</div></li>"
	if got := CompactFindingDetail(input); got != input {
		t.Errorf("joined trailing delimiter: got %q, want original %q", got, input)
	}
}

func TestCompactFindingDetailRetainsBackticksInHTMLAttributes(t *testing.T) {
	for _, input := range []string{
		"See <span title=\"` name and `prefix <!-- literal --> suffix`.\n<!-- decoration -->",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("ambiguous inline attribute: got %q, want original %q", got, input)
		}
	}
	for _, want := range []string{
		"See <span title=\"ordinary\">name</span> and `prefix <!-- literal --> suffix`.",
		"See <span title=\"`\">name</span> and `prefix <!-- literal --> suffix`.",
		"See <span title='x > `'>name</span> and `prefix <!-- literal --> suffix`.",
	} {
		if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
			t.Errorf("inline attributes = %q, want %q", got, want)
		}
	}
}

func TestCompactFindingDetailPictureSeparator(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"Check<picture>icon</picture> this path.", "Check this path."},
		{"Read café<picture>icon</picture> now.", "Read café now."},
		{"Check<picture>one</picture><picture>two</picture> this path.", "Check this path."},
		{"Check<picture>icon</picture>\nNext path.", "Check\nNext path."},
		{"Check <picture>icon</picture>this path.", "Check this path."},
		{"**<picture>icon</picture> Minor**", "**Minor**"},
		{"Done.<picture>icon</picture> Next sentence.", "Done. Next sentence."},
		{"Text. <picture>icon</picture>\n~~~text\nSample text.\n~~~", "Text. \n~~~text\nSample text.\n~~~"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.want {
				t.Fatalf("compact = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompactFindingDetailRetainsCommentLikeHTMLAttributes(t *testing.T) {
	for _, input := range []string{
		"See <span title=\"<!-- sample -->\">sample</span>.",
		"See <span title='> <!-- sample -->'>sample</span>.",
		"See <span title=\"<!-- ai-agent-prompt:start -->sample<!-- ai-agent-prompt:end -->\">sample</span>.",
	} {
		t.Run(input, func(t *testing.T) {
			if got := CompactFindingDetail(input); got != input {
				t.Fatalf("compact = %q, want original %q", got, input)
			}
			if got := CompactFindingDetail("<!-- decoration --> " + input); got != input {
				t.Fatalf("compact with decoration = %q, want %q", got, input)
			}
		})
	}
}

func TestCompactFindingDetailRetainsLiteralHTMLEmphasisPunctuation(t *testing.T) {
	for _, input := range []string{
		"<li><div>Use *.* for the match.</div></li>",
		"<!-- decoration --><li><div>Use _sample_ here.</div></li>",
	} {
		t.Run(input, func(t *testing.T) {
			if got := CompactFindingDetail(input); got != input {
				t.Fatalf("compact = %q, want original %q", got, input)
			}
		})
	}
}

func TestCompactFindingDetailRetainsAmbiguousDisplaySyntax(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"literal reference definition", "<li><div>[note]: /sample</div></li>"},
		{"literal reference after tag", "<!-- decoration --><li><div><strong>Note</strong></div><div>[sample]: /example</div></li>"},
		{"angle-delimited backtick", "See <https://example.test/`> and `prefix <!-- literal --> suffix`."},
		{"adjacent incomplete opener", "<li><div><code>x</code><code>trailing</div></li>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.input {
				t.Fatalf("compact = %q, want original %q", got, tc.input)
			}
		})
	}
}

func TestCompactFindingDetailRetainsUnsupportedDisplayLayout(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"attributed pre", "<li><div>Example</div><pre class=\"sample\"><code>x</code></pre></li>"},
		{"unrecognized pre", "<li><div>Example</div><pre>literal <code>x</code></pre></li>"},
		{"thematic prose", "<li><div>---</div></li>"},
		{"heading prose", "<li><div># Sample</div></li>"},
		{"quote prose", "<li><div>> Sample</div></li>"},
		{"list prose", "<li><div>2. Sample</div></li>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.input {
				t.Fatalf("compact = %q, want original %q", got, tc.input)
			}
		})
	}
}

// An ordered list may start at any number after a quote or another list, though
// not inside a paragraph. The comments below are real comments, as on GitHub.
func TestCompactFindingDetailListAfterAnotherContainer(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"> Prose\n2. a list\n\n    <!-- comment -->", "> Prose\n2. a list"},
		{"- Use `first\n2. <!-- comment --> last`", "- Use `first\n2.  last`"},
		{"1) Use `first\n2. <!-- comment --> last`", "1) Use `first\n2.  last`"},
		{"Use `first\n2. <!-- literal --> last`", "Use `first\n2. <!-- literal --> last`"},
		{"> Prose\n2. a list\n\n       <!-- literal -->", "> Prose\n2. a list\n\n       <!-- literal -->"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailPreservesExplicitDisplaySiblings(t *testing.T) {
	for _, want := range []string{
		"1. First\n2. Second",
		"1. Parent\n   - Child\n2. Sibling",
		"1) First\n2) Second",
	} {
		if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
			t.Errorf("compact = %q, want %q", got, want)
		}
	}
}

func TestCompactFindingDetailPreservesLiteralHTMLBackslash(t *testing.T) {
	for _, input := range []string{`<li><div>Match \. before the suffix.</div></li>`, `<li><div>Use \! for the example.</div></li>`} {
		if got := CompactFindingDetail(input); got != input {
			t.Fatalf("compact = %q, want original %q", got, input)
		}
	}
}

func TestCompactFindingDetailHTMLBlockParagraphBoundary(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"block", "<pre><code>alpha</code></pre>\n    first line\n\n\n    second line", "<pre><code>alpha</code></pre>\n    first line\n\n\n    second line"},
		{"language block", "<pre><code class=\"language-text\">alpha\nbeta</code></pre>\n    first line\n\n\n    second line", "<pre><code class=\"language-text\">alpha\nbeta</code></pre>\n    first line\n\n\n    second line"},
		{"inline", "Use <code>alpha</code> here.\n    first line\n\n\n    second line", "Use <code>alpha</code> here.\n    first line\n\n    second line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.want {
				t.Fatalf("compact = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCompactFindingDetailRetainsUnprovedPresentationBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"HTML indentation", "<li><div>Intro.</div><div>    Keep this as prose.</div></li>"},
		{"HTML tab", "<li><div>Intro.</div><div>\tKeep this as prose.</div></li>"},
		{"HTML block and unmatched inline tick", "Unmatched `tick\n<pre><code>`\nfirst line\n\n\nsecond line</code></pre>"},
		{"emphasis picture boundary", "*alpha*<picture>icon</picture>*beta*"},
		{"emphasis comment boundary", "_alpha_<!-- note -->_beta_"},
		{"adjacent decorations", "*alpha*<picture>icon</picture><!-- note -->*beta*"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.input {
				t.Fatalf("compact = %q, want original %q", got, tc.input)
			}
		})
	}
	if got := CompactFindingDetail("*alpha* <picture>icon</picture> *beta*"); got != "*alpha* *beta*" {
		t.Fatalf("separated emphasis = %q", got)
	}
}

func TestCompactFindingDetailRetainsUnprovedMembershipAndFlanking(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"closing underscore", "_alpha_<!-- note -->beta"},
		{"opening underscore", "alpha<!-- note -->_beta_"},
		{"closing underscore across pictures", "_alpha_<picture>icon</picture><!-- note -->beta"},
		{"multiline item", "<li><div>Steps</div><ul><li><div>First\n\nSecond</div></li></ul></li>"},
		{"multiline item text", "<li><div>Steps</div><ol><li>First\nSecond</li></ol></li>"},
		{"implicit item sibling", "<li><div>Steps</div><ol><li>One<li>Two</ol></li>"},
		{"implicit last item", "<li><div>Steps</div><ol><li>One</ol></li>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.input {
				t.Fatalf("compact = %q, want original %q", got, tc.input)
			}
		})
	}
	for _, tc := range []struct{ input, want string }{
		{"_alpha_ <!-- note -->beta", "_alpha_ beta"},
		{"**<picture>icon</picture> Minor**", "**Minor**"},
		{"<li><div>Steps</div><ol><li>One</li><li>Two</li></ol></li>", "Steps\n\n1. One\n2. Two"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Fatalf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailPreservesLiteralPresentationBoundaries(t *testing.T) {
	for _, input := range []string{
		"Read [label]<!-- note -->(caption).",
		"Read [label]<picture>icon</picture><!-- note -->(caption).",
		"Read [label]<!-- note -->[caption].\n\n[caption]: /docs",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"Read [label] <!-- note -->(caption).", "Read [label] (caption)."},
		{"Read [label]<!-- note -->[caption].", "Read [label][caption]."}, // text: nothing defines caption
		{`<li><div>Use \\sample\path.</div></li>`, `Use \\\\sample\path.`},
		{`<li><div>Use \\\sample.</div></li>`, `Use \\\\\sample.`},
		{`<li><div>Use \sample.</div></li>`, `Use \sample.`},
		{`<li><div>Use <code>\\sample</code>.</div></li>`, "Use `\\\\sample`."},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailRetainsAmbiguousDecorationContexts(t *testing.T) {
	for _, input := range []string{
		"Read !<!-- note -->[guide](/docs).",
		"[guide](/docs \"The ` character\") and `prefix <!-- literal --> suffix`.",
		"[guide](/docs 'The ` character') and `prefix <!-- literal --> suffix`.",
		"[guide](/docs (The ` character)) and `prefix <!-- literal --> suffix`.",
		"<pre>alpha\n\n\nbeta</pre>",
		"<PRE class=\"example\">alpha\n\n\nbeta</PRE>",
		"`<!-- note -->``\nNext",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{`Path C:\\<picture>icon</picture> next.`, `Path C:\\ next.`},
		{`Path C:\<picture>icon</picture> next.`, `Path C:\<picture>icon</picture> next.`},
		{"[guide](/docs \"Ordinary title\") and `prefix <!-- literal --> suffix`.\n<!-- metadata -->", "[guide](/docs \"Ordinary title\") and `prefix <!-- literal --> suffix`."},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailPreservesUnprovedLiteralContexts(t *testing.T) {
	for _, input := range []string{
		"~~~\n<!--\n~~~\nUse `<!-- literal -->\ncontinued`.\n<!-- decoration -->",
		"```text\n<!--\n```\nUse `<!-- literal -->\ncontinued`.\n<!-- decoration -->",
		"~~~\n`literal tick\n~~~\nUse `<!-- literal -->\ncontinued`.\n<!-- decoration -->",
		"[note]<!-- metadata -->: /sample",
		"<pre><code>alpha\n\n\nbeta",
		"<pre><code class=\"language-text\">alpha\n\n\nbeta",
	} {
		want := input
		if strings.HasSuffix(input, "\n<!-- decoration -->") {
			want = strings.TrimSuffix(input, "\n<!-- decoration -->")
		}
		if got := CompactFindingDetail(input); got != want {
			t.Errorf("compact = %q, want %q", got, want)
		}
	}
	want := "[note] : /sample"
	if got := CompactFindingDetail("[note] <!-- metadata -->: /sample"); got != want {
		t.Errorf("spaced boundary = %q, want %q", got, want)
	}
}

func TestCompactFindingDetailRetainsAmbiguousStructuralChanges(t *testing.T) {
	for _, input := range []string{
		"<li><div>Steps</div><ol><li>A</li></ol><ol><li>B</li></ol></li>",
		"<li><div>Steps</div><ul><li>A</li></ul><ul><li>B</li></ul></li>",
		"Use <code class=\"language-html\"><!-- literal --></code>.",
		"Use <CODE>alpha\n\n\nbeta</CODE>.",
		"#<!-- note --> Heading",
		"-<!-- note --> item",
		"1.<!-- note --> item",
		"<!-- note --># Heading",
		"~~<!-- note -->~\nNext",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"# Heading\n<!-- decoration -->", "# Heading"},
		{"Text #<!-- decoration --> Heading", "Text # Heading"},
		{"#<!-- decoration -->tag", "#tag"},
		{"Use <code><!-- literal --></code>.\n<!-- decoration -->", "Use <code><!-- literal --></code>."},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailRetainsUnsupportedLiteralContexts(t *testing.T) {
	for _, input := range []string{
		"[guide]: /docs \"The ` character\"\nUse `prefix <!-- literal --> suffix`.",
		"[guide]: /docs\n  \"The ` character\"\nUse `prefix <!-- literal --> suffix`.",
		"[guide]: /docs \"<!-- literal -->\"",
		"<textarea>alpha\n\n\nbeta</textarea>",
		"<script>alpha\n\n\nbeta</script>",
		"<style>alpha\n\n\nbeta</style>",
		"[guide](/docs \"<!-- literal -->\")",
		"[guide](/docs \"<picture>literal</picture>\")",
		"See <span title=\"<picture>literal</picture>\">sample</span>.",
		"See <span title='<picture>literal</picture>'>sample</span>.",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"[guide](/docs \"Ordinary title\") <!-- decoration -->", "[guide](/docs \"Ordinary title\")"},
		{"See <span title=\"ordinary\">sample</span>.<picture>icon</picture>", "See <span title=\"ordinary\">sample</span>."},
		{"[guide]: /docs \"Ordinary title\"", "[guide]: /docs \"Ordinary title\""},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailRetainsLongLinePrefixText(t *testing.T) {
	prefix := strings.Repeat("-", 256) + "a"
	input := prefix + strings.Repeat("<!-- note -->x", 256)
	want := prefix + strings.Repeat("x", 256)
	if got := CompactFindingDetail(input); got != want {
		t.Errorf("long prose prefix changed: got %d bytes, want %d", len(got), len(want))
	}
	ambiguous := strings.Repeat("-", 256) + "<!-- note -->\nNext"
	if got := CompactFindingDetail(ambiguous); got != ambiguous {
		t.Error("ambiguous long marker prefix must retain original detail")
	}
}

func BenchmarkCompactFindingDetailLongLineDecorationPrefix(b *testing.B) {
	for _, tc := range []struct {
		name string
		n    int
	}{{"small", 256}, {"large", 1024}} {
		b.Run(tc.name, func(b *testing.B) {
			input := strings.Repeat("-", tc.n) + "a" + strings.Repeat("<!-- note -->x", tc.n)
			b.SetBytes(int64(len(input)))
			for b.Loop() {
				_ = CompactFindingDetail(input)
			}
		})
	}
}

func TestCompactFindingDetailDeclinesUnprovedDecorationAndHTMLJoins(t *testing.T) {
	const prompt = "<!-- ai-agent-prompt:start -->metadata<!-- ai-agent-prompt:end -->"
	for _, input := range []string{
		"Before <" + prompt + "!-- required action --> after.",
		"Before <pic" + prompt + "ture>required action</picture> after.",
		"<li><div><p>Use <code>x</code>.</p></div></li>",
		"<li><div><table><tr><td><strong>Use this</strong></td></tr></table></div></li>",
		"<li><div><blockquote>Use <em>this</em>.</blockquote></div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"Before " + prompt + "<!-- metadata --><picture>icon</picture> after.", "Before after."},
		{"<li><div>Use <code>&lt;p&gt;</code>.</div></li>", "Use `<p>`."},
		{"<li><div>Use <strong>this</strong>.</div></li>", "Use **this**."},
		{"<li><div>Use x &lt; y.</div></li>", "Use x &lt; y."},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailDeclinesUnprovedLiteralAndListBoundaries(t *testing.T) {
	for _, input := range []string{
		"See <https:<!-- note -->//example.test>.",
		"See <https:<picture>icon</picture>//example.test>.",
		"<li><div>!<a href=\"/image.png\">diagram</a></div></li>",
		`<li><div>\<a href="/docs">guide</a></div></li>`,
		"<li><div>Steps</div><ol><li>A</li></ol><hr><ol><li>B</li></ol></li>",
		"<li><div>Steps</div><ul><li>A</li></ul><div></div><ul><li>B</li></ul></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"See <https://example.test>. <!-- note -->", "See <https://example.test>."},
		{"<li><div>! <a href=\"/docs\">guide</a></div></li>", "! [guide](/docs)"},
		{"<li><div>Steps</div><ol><li>A</li></ol><div>More steps</div><ol><li>B</li></ol></li>", "Steps\n\n1. A\n\nMore steps\n\n1. B"},
		{"<li><div>Steps</div><ol><li>A</li></ol><hr><ul><li>B</li></ul></li>", "Steps\n\n1. A\n\n- B"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailRetainsSynthesizedLiteralAndIndentation(t *testing.T) {
	for _, input := range []string{
		"Use &am<!-- note -->p; here.",
		"Use &#x2<!-- note -->6; here.",
		"Use &<!-- note -->lt; here.",
		"Intro.\n\n<!-- note -->    Apply the change.",
		"Intro.\n\n<!-- note -->\tApply the change.",
		"See <ht<!-- note -->tps://example.test>.",
		"See <<!-- note -->https://example.test>.",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"See &lt;ht<!-- note -->tps://example.test&gt;.", "See &lt;https://example.test&gt;."},
		{"Use &amp; <!-- note -->here.", "Use &amp; here."},
		{"Use &amp; and <https://example.test>. <!-- note -->", "Use &amp; and <https://example.test>."},
		{"Intro.\n\nNote <!-- note -->    Apply the change.", "Intro.\n\nNote     Apply the change."},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailPreservesLeadingAndContainerLayout(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"  - First\n  - Second", "  - First\n  - Second"},
		{"\n\n  1. First\n  2. Second\n\n", "  1. First\n  2. Second"},
		{"\n   - ~~~\n     <!-- literal -->\n     ~~~\n", "   - ~~~\n     <!-- literal -->\n     ~~~"},
		{"  Ordinary prose.  ", "Ordinary prose."},
		{"  <li><div>Finding</div></li>  ", "Finding"},
		{"<li><div>Finding</div>\n\n    <!-- metadata -->\n<div>End</div></li>", "Finding\n\n    \n\nEnd"},
		{"<!-- d -->\n<li><div>Finding</div>\n\n    <!-- metadata -->\n<div>End</div></li>", "Finding\n\n    \n\nEnd"},
		{"<picture>icon</picture>\n<li><div>Finding</div>\n\n    <!-- metadata -->\n<div>End</div></li>", "Finding\n\n    \n\nEnd"},
		{"<!-- ai-agent-prompt:start -->restatement<!-- ai-agent-prompt:end -->\n<li><div>Finding</div>\n\n    <!-- metadata -->\n<div>End</div></li>", "Finding\n\n    \n\nEnd"},
		{"- Item\n\n<!-- metadata -->", "- Item"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
	for _, input := range []string{
		"<li><div>Steps</div><ul><li>First<hr>More</li></ul></li>",
		"<li><div>Steps</div><ul><li>First<details><summary>More</summary>Extra</details></li></ul></li>",
		"- Item\n\n<!-- metadata -->\n\n    <!-- literal -->",
		"- Item\n\n<!-- metadata -->\n\n\n    example",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
}
