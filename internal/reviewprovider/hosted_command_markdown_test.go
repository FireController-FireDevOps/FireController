package reviewprovider

import (
	"strings"
	"testing"
)

func TestPublicationMarkdownOrdinaryLiteralOwnership(t *testing.T) {
	for _, fixture := range []struct {
		name, source, visible, literal string
	}{
		{"script", "<script>const badge = `one\n\ntwo`;</script>\nordinary visible paragraph\n`literal badge`", "ordinary visible paragraph", "literal badge"},
		{"style", "<style>\nsvg { --sample: `one; }\n\n</style>\nordinary visible paragraph\n`literal badge`", "ordinary visible paragraph", "literal badge"},
		{"textarea", "<textarea>\n`one\n\n</textarea>\nordinary visible paragraph\n`literal badge`", "ordinary visible paragraph", "literal badge"},
		{"ordered continuation", "Ordinary label `prefix\n2. literal badge\nend` and visible suffix", "visible suffix", "literal badge"},
		{"ordinary list", "Ordinary text ` beside its label\n1. visible item `literal badge`", "visible item", "literal badge"},
		{"inline destination", "[manual](https://example.invalid/path`part) then visible text and `literal badge`", "visible text", "literal badge"},
		{"reference destination", "[manual]: https://example.invalid/path`part\n\nvisible text and `literal badge`", "visible text", "literal badge"},
		{"escaped first tick", "visible prefix \\``literal badge` then visible suffix", "visible suffix", "literal badge"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			source := fixture.source
			got := publicationMaskInlineCode(source)
			if len(got) != len(source) || strings.Count(got, "\n") != strings.Count(source, "\n") ||
				!strings.Contains(got, fixture.visible) || strings.Contains(got, fixture.literal) {
				t.Fatalf("wrong literal ownership: %q", got)
			}
		})
	}
}

func TestPublicationOwnsEmptyAngleLinkDestinations(t *testing.T) {
	for _, link := range []string{
		"[manual](<> \"local ` title\")",
		"[manual]: <> \"local ` title\"",
	} {
		got := publicationLinkOwner.FindStringIndex(link)
		if len(got) != 2 || got[0] != 0 || got[1] != len(link) {
			t.Fatalf("expected ownership of the entire local link: %q, %v", link, got)
		}
	}
}
