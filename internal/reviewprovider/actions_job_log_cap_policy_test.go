package reviewprovider

import "testing"

func TestJobLogCapKeepsOnlyUsableWholeLineBoundary(t *testing.T) {
	const limit int64 = 20
	for _, tc := range []struct {
		name                                string
		consumed, complete, total           int64
		unranged, incomplete, wantTruncated bool
		wantCursor                          int64
	}{
		{"below cap", 19, 17, -1, true, true, false, 17},
		{"at cap with usable boundary", 20, 17, -1, true, true, false, 17},
		{"at cap with known exact size", 20, 17, 20, true, true, false, 17},
		{"known larger than cap", 20, 17, 21, true, true, true, 17},
		{"whole-line boundary at cap", 20, 20, -1, true, true, true, -1},
		{"one byte beyond cap", 21, 20, -1, true, true, true, -1},
		{"verified completion at cap", 20, 20, 20, true, false, false, 20},
		{"range continuation is independent", 20, 20, 21, false, true, false, 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := ActionsJobLog{consumedThrough: tc.consumed, NextOffset: tc.complete, ResumeOffset: tc.complete}
			markUnresumableJobLogCap(&out, tc.unranged, tc.incomplete, tc.complete, tc.total, limit)
			if out.Truncated != tc.wantTruncated || out.NextOffset != tc.wantCursor || out.ResumeOffset != tc.wantCursor {
				t.Fatalf("unexpected cap state: truncated=%t next=%d resume=%d", out.Truncated, out.NextOffset, out.ResumeOffset)
			}
		})
	}
}
