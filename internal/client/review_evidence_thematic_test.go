package client

import (
	"strings"
	"testing"
)

func TestCompactFindingDetailPreservesCodeAfterThematicBreak(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"star", "* * *\n\n    <!-- literal -->"},
		{"dash", "- - -\n\n    <!-- literal -->"},
		{"tab", "*\t*\t*\n\n    <!-- literal -->"},
		{"nested", "- Parent\n  * * *\n\n      <!-- literal -->"},
		{"nested_same_line", "- * * *\n\n      <!-- literal -->"},
		{"quoted", "> * * *\n>\n>     <!-- literal -->"},
		{"crlf", "* * *\r\n\r\n    <!-- literal -->"},
		{"contiguous_control", "***\n\n    <!-- literal -->"},
		{"underscore_control", "_ _ _\n\n    <!-- literal -->"},
		{"real_nested_list_control", "- - Child\n\n        <!-- literal -->"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CompactFindingDetail(tc.input + "\n<!-- decoration -->"); got != tc.input {
				t.Fatalf("got %q, want %q", got, tc.input)
			}
		})
	}
	// Two markers do not form a thematic break: these are still list
	// containers, and four columns here are layout rather than code.
	for _, input := range []string{"* *\n\n    <!-- decoration -->", "- * -\n\n    <!-- decoration -->"} {
		if got := CompactFindingDetail(input); strings.Contains(got, "decoration") {
			t.Fatalf("retained ordinary decoration: %q", got)
		}
	}
}

func TestMarkdownThematicBreakStart(t *testing.T) {
	for _, tc := range []struct {
		line string
		want int
	}{
		{"* * *", 0}, {"- - -\r", 0}, {"*\t*\t*", 0}, {"- - - -  ", 0},
		{"- * * *", 2}, {"1. - - -", 3}, {"  * * *", 2},
		{"* *", -1}, {"- * -", -1}, {"- - Child", -1}, {"-", -1},
	} {
		if got := markdownThematicBreakStart(tc.line); got != tc.want {
			t.Errorf("%q break start = %d, want %d", tc.line, got, tc.want)
		}
	}
}
