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

func TestPublicationMarkdownConsecutiveReferenceOwners(t *testing.T) {
	const definitions = "[guide]: /guide\n[manual]: /manual 'literal TICK title'"
	const tail = "\nDocumentation note\nAnother literal TICK"
	run := func(source string) string {
		return publicationMaskInlineCode(strings.ReplaceAll(source, "TICK", string(rune(96))))
	}
	if got := run(definitions + tail); !strings.Contains(got, "Documentation note") {
		t.Fatalf("consecutive reference title masked following prose: %q", got)
	}
	if got := run("Introductory paragraph\n" + definitions + tail); strings.Contains(got, "Documentation note") {
		t.Fatalf("definition-shaped paragraph text became a reference: %q", got)
	}
}

func TestPublicationMarkdownFenceClosingSuffix(t *testing.T) {
	for _, tc := range []struct {
		suffix string
		closes bool
	}{{"", true}, {" \t", true}, {"\u00a0", false}, {"\v", false}} {
		source := strings.ReplaceAll("~~~\n~~~"+tc.suffix+"\nTICKexample\nDocumentation note\nlastTICK\n~~~ \t\n", "TICK", string(rune(96)))
		if got := publicationMaskInlineCode(source); strings.Contains(got, "Documentation note") == tc.closes {
			t.Fatalf("closing suffix %q had incorrect fence ownership: %q", tc.suffix, got)
		}
	}
}
