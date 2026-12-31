package client

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompactFindingDetailRetainsAmbiguousHTMLCodeBoundaries(t *testing.T) {
	for _, input := range []string{
		"<li><div><code>a</code><code>b</code></div></li>",
		"<li><div><code>a</code><code></code><code>b</code></div></li>",
		"<li><div><code>&#96;a</code><!-- metadata --><code>b&#96;</code></div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("adjacent code changed: %q, want unchanged %q", got, input)
		}
	}
	if got := CompactFindingDetail("<li><div><code>a</code> <code>b</code></div></li>"); got != "`a` `b`" {
		t.Errorf("separated code = %q", got)
	}
}

func TestCompactFindingDetailRetainsUnsupportedLineEndingsAndContainers(t *testing.T) {
	for _, input := range []string{
		"Prose\r\r    <!-- keep -->",
		"<li><div>Example</div><pre><code>first&#13;second</code></pre></li>",
		"Prose\n<!-- metadata -->\r\r    <!-- keep -->",
		"- > ~~~\n  > <!-- keep -->\n  > ~~~",
		"> - > ~~~\n>   > <!-- keep -->\n>   > ~~~",
		"- - > ~~~\n    > <!-- keep -->\n    > ~~~",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("unsupported layout changed: %q, want unchanged %q", got, input)
		}
	}
	for _, want := range []string{
		"Prose\r\n\r\n    <!-- keep -->",
		"> - ~~~\n>   <!-- keep -->\n>   ~~~",
		"- Prose\n  > ~~~\n  > <!-- keep -->\n  > ~~~",
		"> - Prose\n>   > ~~~\n>   > <!-- keep -->\n>   > ~~~",
		"- > ~~~\n  > <!-- keep -->\n  > ~~~",
		"- - > ~~~\n    > <!-- keep -->\n    > ~~~",
		"- Item\n\n> ~~~\n> <!-- keep -->\n> ~~~",
	} {
		if got := CompactFindingDetail(want + "\n<!-- metadata -->"); got != want {
			t.Errorf("supported layout = %q, want %q", got, want)
		}
	}
}

func TestCompactFindingDetailNestedMarkerPadding(t *testing.T) {
	// A run of empty nested markers must not turn trailing spaces into content.
	for _, suffix := range []string{"", "   ", "\r"} {
		input := strings.Repeat("- + ", 32) + suffix + "\nEnd"
		if got := CompactFindingDetail(input); got != strings.TrimSpace(input) {
			t.Errorf("marker padding changed: %q", got)
		}
	}
}

func BenchmarkCompactFindingDetailNestedMarkerPadding(b *testing.B) {
	for _, n := range []int{128, 256} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			// A small harmless fixture exercises both scanning passes.
			input := strings.Repeat("- + ", n) + strings.Repeat(" ", 16*n) + "\nEnd `code`"
			for b.Loop() {
				_ = CompactFindingDetail(input)
			}
		})
	}
}
