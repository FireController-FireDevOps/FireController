package client

import (
	"strings"
	"testing"
)

func TestCompactFindingDetailContainerColumnAndParagraph(t *testing.T) {
	for _, want := range []string{
		"> \t~~~\n> <!-- keep -->\n> ~~~",
		"> ~~~\n> <!-- keep -->\n> \t~~~",
		">  > \t~~~\n>  > <!-- keep -->\n>  > \t~~~",
		"> -\t~~~\n>   <!-- keep -->\n>   ~~~",
		"Prose\n2. not a list\n\n    <!-- keep -->",
		"- Prose `first\n  2. <!-- keep --> last`",
		">     <!-- keep -->\n> \t  <picture>keep</picture>",
		"- Prose\n  2. not a list\n\n      <!-- keep -->",
		"1. First\n2. Second\n\n       <!-- keep -->",
		"Prose\n\n2. List\n\n       <!-- keep -->",
	} {
		if got := CompactFindingDetail(want + "\n<!-- decoration -->"); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	want := "> ~~~\n> <!-- keep -->\n> \t~~~\n> "
	if got := CompactFindingDetail(want + "<!-- decoration -->\nEnd"); strings.Contains(got, "decoration") || !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "End") {
		t.Errorf("tabbed closer consumed prose: %q", got)
	}
}

func TestCompactFindingDetailUnmatchedHTMLCodeControls(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		// Unfinished tags must not pair up into code that shows "&amp;" as it is.
		{"<li><div>" + strings.Repeat("<code>&amp;", 32) + "</div></li>", "<li><div>" + strings.Repeat("<code>&amp;", 32) + "</div></li>"},
		{"<li><div>a <code>&amp;b</div></li>", "a `&amp;b"},
		{"<li><div><pre><code>x</code> prose</div></li>", "<pre>`x` prose"},
		{"<li><div><pre><code class=\"language-go\">x</div></li>", "<pre><code class=\"language-go\">x"},
		{"<li><div><code>x</code><code>trailing</div></li>", "<li><div><code>x</code><code>trailing</div></li>"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func BenchmarkCompactFindingDetailUnmatchedHTMLCode(b *testing.B) {
	for _, tc := range []struct {
		name string
		n    int
	}{
		{"small", 128}, {"large", 256},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := "<li><div>" + strings.Repeat("<code>&amp;", tc.n) + "</div></li>"
			for b.Loop() {
				_ = CompactFindingDetail(input)
			}
		})
	}
}
