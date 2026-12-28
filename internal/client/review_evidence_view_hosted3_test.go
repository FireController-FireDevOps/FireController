package client

import (
	"strings"
	"testing"
)

func TestCompactFindingDetailRetainsUnsafeHTMLCodeConversion(t *testing.T) {
	for _, input := range []string{
		"<li><div>Use <code>first&#10;&lt;!-- literal --&gt;</code> here.</div></li>",
		"<li><div>Use <code>first\nsecond</code> here.</div></li>",
		"<li><div>Use <code>first&#13;&#10;second</code> here.</div></li>",
		"<li><div><!-- decoration -->Use <code class=\"language-html\">x</code> here.</div></li>",
		"<li><div>Use <code data-example=\"yes\">x</code> here.</div></li>",
		"<li><div>Use x</code> here.</div></li>",
	} {
		if got := CompactFindingDetail(input); got != input {
			t.Errorf("unsafe conversion changed detail: %q, want %q", got, input)
		}
	}
	for _, tc := range []struct{ input, want string }{
		{"<li><div>Use <code>x</code> here.</div></li>", "Use `x` here."},
		{"<li><div>Use <code>&lt;!-- literal --&gt;</code> here.</div></li>", "Use `<!-- literal -->` here."},
		{"<li><div><pre><code class=\"language-html\">first\n&lt;!-- literal --&gt;</code></pre></div></li>", "```html\nfirst\n<!-- literal -->\n```"},
		{"<li><div>Check <code>example", "Check `example"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("supported conversion = %q, want %q", got, tc.want)
		}
	}
}

func TestCompactFindingDetailStandaloneCommentEndsParagraph(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"<!-- metadata -->\n    <!-- literal -->", "    <!-- literal -->"},
		{"<!-- metadata\nmore -->\n    <!-- literal -->", "    <!-- literal -->"},
		{"<!-- metadata -->\r\n    <!-- literal -->", "    <!-- literal -->"},
		{"Prose\n<!-- metadata -->\n    <!-- literal -->", "Prose\n\n    <!-- literal -->"},
	} {
		if got := CompactFindingDetail(tc.input); got != tc.want {
			t.Errorf("standalone comment hid code: %q, want %q", got, tc.want)
		}
	}
	for _, input := range []string{
		"> <!-- metadata -->\n>     <!-- literal -->",
		"- <!-- metadata -->\n      <!-- literal -->",
	} {
		if got := CompactFindingDetail(input); !strings.Contains(got, "<!-- literal -->") || strings.Contains(got, "metadata") {
			t.Errorf("container comment hid code: %q", got)
		}
	}
	ambiguous := "<!-- metadata --> trailing text\n    <!-- literal -->"
	if got := CompactFindingDetail(ambiguous); got != ambiguous {
		t.Errorf("ambiguous closing line changed: %q", got)
	}
	for _, input := range []string{
		"Prose <!-- metadata -->\n    <!-- decoration -->",
		"Prose\n    <!-- metadata -->\n    <!-- decoration -->",
	} {
		if got := CompactFindingDetail(input); got != "Prose" {
			t.Errorf("prose or indentation changed: %q", got)
		}
	}
}
