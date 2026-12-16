package reviewprovider

import (
	"strings"
	"testing"
)

func TestPublicationInlineMaskKeepsOrdinaryMarkdownBoundaries(t *testing.T) {
	backtick := string(rune(96))
	cases := []struct {
		name      string
		body      string
		visible   bool
		rawCloser string
	}{
		{"noninterrupting ordered marker", "Example: " + backtick + "first\n2. example placeholder\nlast" + backtick, false, ""},
		{"mixed thematic characters", "Example: " + backtick + "first\n*-*\nexample placeholder\nlast" + backtick, false, ""},
		{"actual thematic break", "Example: " + backtick + "first\n* * *\nexample placeholder\nlast" + backtick, true, ""},
		{"actual ordered item boundary", "1. " + backtick + "first\n2. example placeholder\nlast" + backtick, true, ""},
		{"raw html preserves closer", "<PRE>\n\n" + backtick + "</pRe>" + backtick + "\nexample placeholder", true, "</pRe>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			masked := publicationMaskInlineCode(tc.body)
			if strings.Contains(masked, "example placeholder") != tc.visible {
				t.Fatalf("placeholder visibility: %q", masked)
			}
			if tc.rawCloser != "" && !strings.Contains(masked, tc.rawCloser) {
				t.Fatalf("raw closing tag was masked: %q", masked)
			}
		})
	}
}
