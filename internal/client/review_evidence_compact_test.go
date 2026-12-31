package client

import (
	"strings"
	"testing"
)

// Prose from an HTML finding that only looks like Markdown syntax converts when
// the result still reads the same, and stays as it was when it does not.
func TestCompactFindingDetailConvertsHTMLProseThatReadsTheSame(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"<li><div>Keep snake_case_name and <code>x</code>.</div></li>", "Keep snake_case_name and `x`."},
		{"<li><div>Read items[0] in <em>one</em> pass.</div></li>", "Read items[0] in _one_ pass."},
		{"<li><div>Compute a * b with <strong>care</strong>.</div></li>", "Compute a * b with **care**."},
		{"<li><div>Use `<div>` rather than `<li>`.</div></li>", "Use `<div>` rather than `<li>`."},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("compact = %q, want %q", got, tc.want)
		}
	}
	for _, input := range []string{
		"<li><div>Match *.go and *.md with <code>x</code>* and *y*.</div></li>",
		"<li><div>Example:</div>\n\n~~~html\n<div>Heading</div>\n~~~\n\n<div>Follow <em>up</em>.</div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("compact = %q, want original %q", got, input)
		}
	}
	// An indented example can spell exactly the provider's wrapper.
	if want := "    <li><div>Item</div></li>"; CompactFindingDetail(want+"\n\n<!-- decoration -->") != want {
		t.Error("indented example was read as the provider's wrapper")
	}
}

// A comment between the tags of a kept wrapper used to end an HTML block.
func TestCompactFindingDetailCommentBetweenKeptTags(t *testing.T) {
	input := "<ol>\n<li>\n\nUse `<!-- literal -->`.\n\n</li>\n<!-- metadata -->\n</ol>"
	want := "<ol>\n<li>\n\nUse `<!-- literal -->`.\n\n</li>\n\n</ol>"
	if got := CompactFindingDetail(input); got != want {
		t.Errorf("compact = %q, want %q", got, want)
	}
}

func TestCompactFindingDetailLeavesOversizedDetail(t *testing.T) {
	for name, input := range map[string]string{
		"long":  "<!-- decoration -->\n\n" + strings.Repeat("word ", maxCompactDetail/5),
		"links": "<!-- decoration -->\n\n" + strings.Repeat("[a](", maxCompactLinks+1),
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("%s detail changed: %d bytes, want %d", name, len(got), len(input))
		}
	}
	// A hosted comment holds at most 65,536 characters.
	input := strings.Repeat("Some prose with `code`.\n", 65536/24) + "\n<!-- decoration -->"
	if got := CompactFindingDetail(input); strings.Contains(got, "decoration") {
		t.Error("the longest hosted comment kept its decoration")
	}
}
