package reviewprovider

import (
	"errors"
	"io"
	"strings"
	"testing"
)

type interruptedLogFixture struct{}

func (interruptedLogFixture) Read([]byte) (int, error) {
	return 0, errors.New("synthetic read interrupted")
}

func TestUnrangedLogExcerptResumeRequiresProgressAfterInterruption(t *testing.T) {
	const prefix = "ok\n##[error] failed\n"
	for _, tc := range []struct {
		name     string
		from     int64
		cut      bool
		wantErr  bool
		wantNext int64
	}{
		{"prefix ends before resume", int64(len(prefix) + 2), true, true, -1},
		{"prefix ends at resume", int64(len(prefix)), true, true, -1},
		{"partial replay advances resume", 3, true, false, int64(len(prefix))},
		{"complete replay reports suffix only", 3, false, false, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader = strings.NewReader(prefix)
			if tc.cut {
				body = io.MultiReader(body, interruptedLogFixture{})
			}
			got, err := scanUnrangedJobLogExcerptFrom(t.Context(), body, tc.from)
			if tc.wantErr {
				var diagnostic *Error
				if !errors.As(err, &diagnostic) || diagnostic.Code != "provider_unavailable" ||
					got.ScannedBytes != 0 || got.ResumeOffset > 0 || len(got.Excerpts) != 0 {
					t.Fatalf("unqualified continuation exposed a cursor or facts: %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.ResumeOffset != tc.wantNext || got.ScannedBytes != int64(len(prefix))-tc.from ||
				got.TotalLines != 1 || got.Failures != 1 || got.Truncated {
				t.Fatalf("legitimate resume coverage changed: %+v, %v", got, err)
			}
		})
	}
}

func TestUnrangedExcerptRetainsOnlyWholeSuffixWithinBudget(t *testing.T) {
	const body = "first\nmiddle\nlast\n"
	for _, tc := range []struct {
		name                string
		from, limit         int64
		wantLines           int
		wantScan, wantTotal int64
		truncated           bool
	}{
		{"start", 0, 30, 3, 18, 18, false},
		{"line boundary", 6, 30, 2, 12, 18, false},
		{"inside line", 8, 30, 1, 5, 18, false},
		{"past EOF", 20, 30, 0, 0, 18, false},
		{"prefix consumes allowance", 20, 10, 0, 0, 10, true},
		{"suffix consumes remaining allowance", 6, 13, 1, 7, 13, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := scanUnrangedJobLogExcerptFromWithin(t.Context(), strings.NewReader(body), tc.from, tc.limit)
			if err != nil || got.TotalLines != int64(tc.wantLines) || got.ScannedBytes != tc.wantScan ||
				got.TotalBytes != tc.wantTotal || got.ResumeOffset != -1 || got.Truncated != tc.truncated {
				t.Fatalf("ordinary suffix coverage: %+v, %v", got, err)
			}
		})
	}
}
