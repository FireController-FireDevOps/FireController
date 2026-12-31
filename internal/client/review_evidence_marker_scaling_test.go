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

func BenchmarkCompactFindingDetailMaxMarkerPrefixCollision(b *testing.B) {
	input := collisionMarker + strings.Repeat("_", maxCompactDetail-128) +
		strings.Repeat(" `<!-- literal -->`", 4)
	b.SetBytes(int64(len(input)))
	b.ReportAllocs()
	for b.Loop() {
		_ = CompactFindingDetail(input)
	}
}
