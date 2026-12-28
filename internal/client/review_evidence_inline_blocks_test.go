package client

import "testing"

func TestCompactFindingDetailKeepsInlineCodeWithinMarkdownBlocks(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"heading", "Unmatched `tick\n# Heading\nUse `<!-- literal -->`."},
		{"blank", "Unmatched `tick\n\nUse `<!-- literal -->`."},
		{"space_blank", "Unmatched `tick\n \t\nUse `<!-- literal -->`."},
		{"crlf_blank", "Unmatched `tick\r\n\r\nUse `<!-- literal -->`."},
		{"setext", "Unmatched `tick\n===\nUse `<!-- literal -->`."},
		{"thematic", "Unmatched `tick\n***\nUse `<!-- literal -->`."},
		{"list", "Unmatched `tick\n- Use `<!-- literal -->`."},
		{"quote", "Unmatched `tick\n> Use `<!-- literal -->`."},
		{"list_heading", "- Unmatched `tick\n  # Heading\n  Use `<!-- literal -->`."},
		{"fence", "Unmatched `tick\n~~~\n`<!-- literal -->`\n~~~"},
		{"multiline", "Use `first\n<!-- literal -->` then done."},
		{"quote_multiline", "> Use `first\n> <!-- literal -->` then done."},
		{"list_multiline", "- Use `first\n  <!-- literal -->` then done."},
		{"indented_multiline", "Use `first\n    <!-- literal -->` then done."},
		{"new_quote_after_heading", "> # Heading\nUnmatched `tick\n> Use `<!-- literal -->`."},
		{"lazy_nested_quote_resumed", "> > Use `first\n> continued\n> > more <!-- literal -->` then done."},
		{"lazy_quote_multiline", "> Use `first\ncontinued <!-- literal -->` then done."},
		{"lazy_quote_resumed", "> Use `first\ncontinued\n> more <!-- literal -->` then done."},
		{"lazy_list_multiline", "- Use `first\ncontinued <!-- literal -->` then done."},
		{"noninterrupting_ordered_marker", "Use `first\n2. continued <!-- literal -->` then done."},
		{"not_heading", "Use `first\n#Not a heading <!-- literal -->` then done."},
		{"heading_inline", "# Use `<!-- literal -->`."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input); got != tc.input {
				t.Fatalf("inline code changed: got %q, want %q", got, tc.input)
			}
		})
	}
}
