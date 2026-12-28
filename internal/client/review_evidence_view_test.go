package client

import (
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
	// The second finding of Hosted #8 on FireController #236, as stored.
	stored := `<li><div><strong>Document hostname resolution for the remote-service recipe.</strong></div>
<div><code>docs/page-pictures.md</code>, lines <code>70</code> · <strong>Functional Correctness</strong> · <strong>Minor</strong> · <strong>Low value</strong></div>
<div>Without <code>FC_PAGE_PICTURE_CONNECT_TO</code>, Chromium resolves the FireController hostname normally. If the recommended egress restriction prevents access to the configured resolver, captures fail unless a suitable host mapping already exists.</div>
<div>Document that this recipe requires hostname resolution compatible with the isolation rules, for example a static host mapping. Whether the current setup fails depends on the operator&apos;s resolver and network configuration.</div>
<!-- cr-comment:v1:896935e7ad343b92dc602465 --></li>`
	want := "**Document hostname resolution for the remote-service recipe.**\n\n" +
		"`docs/page-pictures.md`, lines `70` · **Functional Correctness** · **Minor** · **Low value**\n\n" +
		"Without `FC_PAGE_PICTURE_CONNECT_TO`, Chromium resolves the FireController hostname normally. If the recommended egress restriction prevents access to the configured resolver, captures fail unless a suitable host mapping already exists.\n\n" +
		"Document that this recipe requires hostname resolution compatible with the isolation rules, for example a static host mapping. Whether the current setup fails depends on the operator's resolver and network configuration."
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
