package reviewprovider

import (
	"slices"
	"testing"
)

func TestPublicationScanRetainsVisibleLiteralProse(t *testing.T) {
	tests := []struct{ body, visible string }{
		{"notes ` unfinished <!-- note --> visible item", " visible item"},
		{"``` invalid ` fence\nvisible item", "visible item"},
	}
	for _, tt := range tests {
		if lines := publicationScanLines(publicationMaskInlineCode(tt.body), true); !slices.Contains(lines, tt.visible) {
			t.Errorf("missing visible prose: %q", lines)
		}
	}
}
