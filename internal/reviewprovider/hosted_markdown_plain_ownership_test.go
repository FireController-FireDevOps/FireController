package reviewprovider

import (
	"strings"
	"testing"
)

func TestPublicationMarkdownPlainTitleAndIndentOwnership(t *testing.T) {
	for _, body := range []string{
		"[manual](https://example.invalid \"literal TICK title\")\nDocumentation note\nAnother literal TICK",
		"[manual]: https://example.invalid 'literal TICK title'\nDocumentation note\nAnother literal TICK",
	} {
		body = strings.ReplaceAll(body, "TICK", string(rune(96)))
		if got := publicationMaskInlineCode(body); !strings.Contains(got, "Documentation note") {
			t.Fatalf("title masked ordinary following prose: %q", got)
		}
	}
	for _, middle := range []string{"    # heading example", "    > quote example", "    <section>example"} {
		body := strings.ReplaceAll("Example TICKstart\n"+middle+"\nDocumentation note\nendTICK", "TICK", string(rune(96)))
		if got := publicationMaskInlineCode(body); strings.Contains(got, "Documentation note") {
			t.Fatalf("indented literal ended paragraph prematurely: %q", got)
		}
	}
}

func TestPublicationMarkdownBlockTerminators(t *testing.T) {
	for _, source := range []string{
		"Example: TICKfirst\r\r\nDocumentation note\nlastTICK",
		"<!-- docs\n--> TICK\nDocumentation note\nlastTICK",
		"<!-- docs --> TICK\nDocumentation note\nlastTICK",
	} {
		body := strings.ReplaceAll(source, "TICK", string(rune(96)))
		if got := publicationMaskInlineCode(body); !strings.Contains(got, "Documentation note") {
			t.Fatalf("block boundary masked following ordinary prose: %q", got)
		}
	}
}

func TestPublicationFenceDelimiterInfoString(t *testing.T) {
	tick := string(rune(96))
	for _, tc := range []struct {
		line  string
		width int
	}{
		{strings.Repeat(tick, 3) + "go", 3},
		{strings.Repeat(tick, 3) + "example" + strings.Repeat(tick, 3) + " ordinary text", 0},
		{"~~~ info" + tick, 3},
	} {
		if _, width := publicationFenceDelimiter(tc.line, 0); width != tc.width {
			t.Errorf("fence width for %q = %d, want %d", tc.line, width, tc.width)
		}
	}
}
