package client

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompactFindingDetailKeepsUnmatchedHTMLDelimiters(t *testing.T) {
	for _, opener := range []string{"<code>", "<pre><code>", "<pre><code class=\"language-go\">", "<!--", "<picture>"} {
		t.Run(opener, func(t *testing.T) {
			input := strings.Repeat(opener, 256) + "truncated finding prose"
			if got := CompactFindingDetail(input); got != input {
				t.Fatalf("truncated finding changed: got %d bytes, want %d", len(got), len(input))
			}
		})
	}
}

func BenchmarkCompactFindingDetailUnmatchedHTML(b *testing.B) {
	for _, tc := range []struct{ name, opener string }{
		{"code", "<code>"},
		{"comment", "<!--"},
		{"picture", "<picture>"},
	} {
		for _, n := range []int{128, 512, 2048} {
			b.Run(fmt.Sprintf("%s/%d", tc.name, n), func(b *testing.B) {
				input := strings.Repeat(tc.opener, n)
				b.SetBytes(int64(len(input)))
				b.ReportAllocs()
				for b.Loop() {
					_ = CompactFindingDetail(input)
				}
			})
		}
	}
}

func TestCompactFindingDetailKeepsRepeatedPicturesWithEscapedCloser(t *testing.T) {
	input := strings.Repeat("<picture>", 512) + strings.Repeat("\\", 1025) + "</picture>"
	if got := CompactFindingDetail(input); got != input {
		t.Fatalf("escaped closing marker changed: got %d bytes, want %d", len(got), len(input))
	}
}

func BenchmarkCompactFindingDetailMaxUnmatchedHTML(b *testing.B) {
	// This near-transport-limit case is deliberately separate from the
	// small scaling benchmark so the old quadratic baseline can be measured
	// without running its pathological full-size input.
	for _, tc := range []struct{ name, opener string }{
		{"code", "<code>"},
		{"comment", "<!--"},
		{"picture", "<picture>"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			input := strings.Repeat(tc.opener, (4<<20)/len(tc.opener))
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			for b.Loop() {
				_ = CompactFindingDetail(input)
			}
		})
	}
}
