package client

import (
	"fmt"
	"strings"
	"testing"
)

const collisionMarker = "\x00fc-quoted-code:"

func TestCompactFindingDetailPreservesLiteralMarkerCollisions(t *testing.T) {
	literals := collisionMarker + strings.Repeat("_", 256) + " " +
		collisionMarker + "_0:0; " + collisionMarker + "_1:1;"
	want := literals + " `<!-- literal -->` <code><!-- literal --></code>"
	input := want + "\n\n<!-- decoration -->"
	if got := CompactFindingDetail(input); got != want {
		t.Fatalf("literal marker or code changed: got %d bytes, want %d", len(got), len(want))
	}
}

func BenchmarkCompactFindingDetailMarkerPrefixCollision(b *testing.B) {
	for _, n := range []int{256, 1024, 4096} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			input := collisionMarker + strings.Repeat("_", n) + " `<!-- literal -->`"
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			for b.Loop() {
				_ = CompactFindingDetail(input)
			}
		})
	}
}

func TestQuotedCodePrefixIsShortAndAbsent(t *testing.T) {
	// Occupy every candidate below the count; the final one is absent.
	var occupied strings.Builder
	for i := range 8 {
		fmt.Fprintf(&occupied, "%s_%d:", collisionMarker, i)
	}
	input := occupied.String()
	if prefix := quotedCodePrefix(input); prefix != collisionMarker+"_8:" || strings.Contains(input, prefix) {
		t.Fatal("failed to select the unoccupied bounded suffix")
	}
	// A long source collision must not create a long replacement prefix.
	input = collisionMarker + strings.Repeat("_", 1<<20)
	if prefix := quotedCodePrefix(input); strings.Contains(input, prefix) || len(prefix) > len(collisionMarker)+3 {
		t.Fatal("replacement prefix was occupied or excessively long")
	}
	// More than nine occurrences exercise fixed-width decimal candidates.
	occupied.Reset()
	for i := range 12 {
		fmt.Fprintf(&occupied, "%s_%02d:", collisionMarker, i)
	}
	input = occupied.String()
	if prefix := quotedCodePrefix(input); prefix != collisionMarker+"_12:" || strings.Contains(input, prefix) {
		t.Fatal("failed to select the unoccupied two-digit suffix")
	}
}

func BenchmarkCompactFindingDetailMaxMarkerPrefixCollision(b *testing.B) {
	// Run only after the correction: the old baseline constructs a
	// quadratic sequence of increasingly large prefix strings.
	input := collisionMarker + strings.Repeat("_", (4<<20)-128) +
		strings.Repeat(" `<!-- literal -->`", 4)
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	for b.Loop() {
		_ = CompactFindingDetail(input)
	}
}
