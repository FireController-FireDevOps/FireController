package logring

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRingKeepsWholeLinesAndMatchesRecentOnes(t *testing.T) {
	now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	r := &Ring{now: func() time.Time { return now }}
	r.Write([]byte("old review_operation_a\n"))
	now = now.Add(time.Hour)
	r.Write([]byte("new review_operation_a part"))
	r.Write([]byte("ial\nunrelated\n"))
	got := r.Match(now.Add(-time.Minute), 5, "review_operation_a")
	if len(got) != 1 || got[0] != "new review_operation_a partial" {
		t.Fatalf("got %q", got)
	}
	if all := r.Match(time.Time{}, 5, "review_operation_a"); len(all) != 2 || all[0] != "old review_operation_a" {
		t.Fatalf("oldest first: %q", all)
	}
	if r.Match(time.Time{}, 5, "") != nil {
		t.Fatal("empty needle matched")
	}
}

func TestRingClipsLongLinesWithoutLosingFollowingLines(t *testing.T) {
	var r Ring
	prefix := strings.Repeat("a", maxLine)
	r.Write([]byte(prefix + "discarded\nnext\n"))
	got := r.Match(time.Time{}, 2, "a", "next")
	if len(got) != 2 || got[0] != prefix || got[1] != "next" {
		t.Fatalf("unexpected clipped lines: %q", got)
	}
}

func BenchmarkRingLongLine(b *testing.B) {
	var r Ring
	line := []byte(strings.Repeat("a", 64<<10) + "\n")
	b.ReportAllocs()
	for b.Loop() {
		r.Write(line)
	}
}

func TestRingMatchScansPastBackwardClockStep(t *testing.T) {
	since := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	now := since.Add(time.Minute)
	r := &Ring{now: func() time.Time { return now }}
	r.Write([]byte("match first\n"))
	now = since.Add(-time.Minute)
	r.Write([]byte("match old stamp\n"))
	now = since.Add(2 * time.Minute)
	r.Write([]byte("match last\n"))
	got := r.Match(since, 2, "match")
	if len(got) != 2 || got[0] != "match first" || got[1] != "match last" {
		t.Fatalf("missed matching recent line across clock step: %q", got)
	}
}

func TestRingClippedPartialDiscardsUntilNewline(t *testing.T) {
	var r Ring
	prefix := strings.Repeat("a", maxLine)
	for _, chunk := range []string{prefix[:maxLine-1], prefix[maxLine-1:],
		"discarded", strings.Repeat("discarded", maxLine), "discarded", "\nnext\n", "after", "\n"} {
		r.Write([]byte(chunk))
		if len(r.partial) > maxLine {
			t.Fatal("partial buffer exceeded its bound")
		}
	}
	if r.Match(time.Time{}, 10, "discarded") != nil {
		t.Fatal("a continuation of the clipped line became a new line")
	}
	got := r.Match(time.Time{}, 10, "a", "next")
	if len(got) != 3 || got[0] != prefix || got[1] != "next" || got[2] != "after" {
		t.Fatalf("unexpected logical lines: %q", got)
	}
	if r.next != 3 {
		t.Fatalf("clipped continuation emitted unexpected entries: %d", r.next)
	}
}

func TestRingClipsWithoutSplittingUTF8(t *testing.T) {
	for _, width := range []string{"é", "€", "🌈"} {
		for partial := 1; partial < len(width); partial++ {
			prefix := strings.Repeat("a", maxLine-partial)
			line := prefix + width + "discarded"
			for _, chunks := range [][]string{
				{line + "\nnext\n"},
				{line, "\nnext\n"},
				{prefix, width[:partial], width[partial:] + "discarded\nnext\n"},
				{prefix, width[:partial], width[partial:], "discarded", "\nnext\n"},
			} {
				var r Ring
				for _, chunk := range chunks {
					r.Write([]byte(chunk))
					if len(r.partial) > maxLine {
						t.Fatal("partial buffer exceeded byte bound")
					}
				}
				got := r.Match(time.Time{}, 10, "a", "next", "discarded")
				if len(got) != 2 || got[0] != prefix || !utf8.ValidString(got[0]) || got[1] != "next" || r.next != 2 {
					t.Fatalf("width %d split %d: unexpected entries %q", len(width), partial, got)
				}
			}
		}
	}
}

func TestRingPreservesCompleteRunesAndUnclippedBytes(t *testing.T) {
	var r Ring
	exact := strings.Repeat("a", maxLine-len("🌈")) + "🌈"
	r.Write([]byte(exact[:maxLine-1]))
	r.Write([]byte(exact[maxLine-1:] + "discarded\n"))
	raw := "raw\xe2\x82"
	r.Write([]byte(raw + "\n"))
	got := r.Match(time.Time{}, 10, "a", "raw")
	if len(got) != 2 || got[0] != exact || got[1] != raw {
		t.Fatalf("unexpected entries %q", got)
	}
}
