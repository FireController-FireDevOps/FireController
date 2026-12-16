package reviewprovider

import (
	"strings"
	"testing"
)

func TestArchitectureOrdinaryHeadingDoesNotClaimInventory(t *testing.T) {
	body := "### Architecture review checklist\n\n### Architecture review"
	lines, sound := scanFindingLines(body, true)
	rows, header, valid := readArchitectureRows(body, lines)
	if !sound || !valid || header != -1 || len(rows) != 0 {
		t.Fatalf("ordinary headings claimed inventory: rows=%v header=%d sound=%t valid=%t", rows, header, sound, valid)
	}
}

func TestArchitectureScopeLexerPreservesMarkdownLines(t *testing.T) {
	body := "Notes with `ordinary\r\ncode` and <em>prose</em>.\r\n\r\nFinal paragraph."
	lines := architectureScopeLines(body)
	if len(lines) != 4 || strings.Contains(lines[0], "ordinary") || strings.Contains(lines[1], "code") ||
		!strings.Contains(lines[1], "<em>prose</em>") || lines[3] != "Final paragraph." {
		t.Fatalf("unexpected line ownership: %q", lines)
	}
}
