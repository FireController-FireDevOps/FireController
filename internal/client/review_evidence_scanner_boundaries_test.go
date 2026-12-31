package client

import (
	"strings"
	"testing"
)

func TestCompactFindingDetailBoundsHTMLListExpansion(t *testing.T) {
	// Modest negative control: the old implementation expands this into
	// thousands of spaces, yet remains safe to execute as a test.
	deep := "<li><div>" + strings.Repeat("<ul><li>", 128) + "x" + strings.Repeat("</li></ul>", 128) + "</div></li>"
	input := deep + "\n<!-- provider decoration -->"
	if got := CompactFindingDetail(input); got != input {
		t.Fatalf("over-depth conversion did not retain original detail: %d bytes, want %d", len(got), len(input))
	}
}

func TestCompactFindingDetailPreservesEmptyListFence(t *testing.T) {
	for _, marker := range []string{"-", "+", "*", "1.", "12)"} {
		indent := strings.Repeat(" ", len(marker)+3)
		content := strings.Repeat(" ", len(marker)+1)
		for _, pad := range []string{"", " ", "    "} {
			want := marker + pad + "\n" + indent + "```html\n" + content + "<!-- literal -->\n" + indent + "```"
			if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
				t.Errorf("empty list fence = %q, want %q", got, want)
			}
		}
	}
	// The comment starts an HTML block, so the backticks are not a code span.
	// Removing the comment would make them one.
	input := "Paragraph with `inline\n+\n<!-- comment --> continued` span.\n<!-- decoration -->"
	if got := CompactFindingDetail(input); got != input {
		t.Fatalf("removing the comment joined a code span: %q", got)
	}
}

func TestCompactFindingDetailPreservesDecodedLiteralMarker(t *testing.T) {
	input := "<li><div>\x00fc-quoted-&#99;ode:0; `x`</div></li>"
	want := "\x00fc-quoted-code:0; `x`"
	if got := CompactFindingDetail(input); got != want {
		t.Fatalf("decoded marker was replaced: %q, want %q", got, want)
	}
}

func TestCompactFindingDetailDoesNotEmitEmptyHTMLCodeDelimiters(t *testing.T) {
	input := "<li><div>before<code></code>after <code>x</code></div></li>"
	if got := CompactFindingDetail(input); got != "beforeafter `x`" {
		t.Fatalf("empty code element added content: %q", got)
	}
}

func TestCompactFindingDetailBoundsHTMLCodeIndentation(t *testing.T) {
	// Depth alone does not bound the multiline code expansion.
	input := "<li><div>" + strings.Repeat("<ul><li>", 24) + "<pre><code>" +
		strings.Repeat("x\n", 100000) + "</code></pre>" + strings.Repeat("</li></ul>", 24) + "</div></li>"
	if got := CompactFindingDetail(input); got != input {
		t.Fatalf("over-budget code expansion did not retain input: %d bytes", len(got))
	}
}

func TestCompactFindingDetailNeedsNoReservedMarker(t *testing.T) {
	input := "<li><div>\x00fc-quoted-<code></code>code:0; `x`</div></li>"
	if got := CompactFindingDetail(input); got != "\x00fc-quoted-code:0; `x`" {
		t.Fatalf("text like the old scanner's markers = %q", got)
	}
}
