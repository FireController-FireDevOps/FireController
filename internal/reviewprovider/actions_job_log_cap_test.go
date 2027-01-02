package reviewprovider

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestUnrangedJobLogAbsoluteCapKeepsOnlyCompleteLines(t *testing.T) {
	const capBytes int64 = 8
	for _, tc := range []struct {
		name, body       string
		offset, complete int64
		lines            int
		truncated        bool
	}{
		{"crossing line", "ok\nabc\nlonger\n", 0, 7, 2, true},
		{"request beyond prefix", "ok\nabc\nlonger\n", 9, 7, 0, true},
		{"exact EOF no newline", "ok\nabcde", 0, 8, 2, false},
		{"exact EOF newline", "ok\nabcd\n", 0, 8, 2, false},
		{"no complete line before cap", "longer-than-cap", 0, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := scanJobLogPageWithin(t.Context(), strings.NewReader(tc.body), 0, int64(len(tc.body)), tc.offset, false, capBytes)
			if err != nil || out.Truncated != tc.truncated || out.ScannedBytes != tc.complete || out.TotalBytes != tc.complete || len(out.Page) != tc.lines || out.NextOffset != -1 || out.ResumeOffset != -1 {
				t.Fatalf("unranged cap result: %+v, %v", out, err)
			}
		})
	}
	out, end, err := scanJobLogWithin(strings.NewReader("longer-than-cap"), 50, -1, true, false, capBytes)
	if err != nil || !out.Truncated || end != 50 || out.TotalLines != 0 || out.ScannedBytes != 0 {
		t.Fatalf("discarded leading fragment crosses cap: %+v, end=%d, %v", out, end, err)
	}
}

func TestUnrangedJobLogCapPreservesUsablePageCursor(t *testing.T) {
	line := strings.Repeat("x", 400) + "\n"
	body := strings.Repeat(line, 120)
	const capBytes int64 = 40 << 10
	out, err := scanJobLogPageWithin(t.Context(), strings.NewReader(body), 0, int64(len(body)), 0, false, capBytes)
	if err != nil || !out.Truncated || out.NextOffset <= 0 || out.NextOffset >= capBytes || out.NextOffset%int64(len(line)) != 0 {
		t.Fatalf("usable prefix continuation lost: %+v, %v", out, err)
	}
}

func TestUnrangedJobLogResumeAtAbsoluteCapHasNoResume(t *testing.T) {
	const prefix = "ok\n##[error] failed\n"
	for _, body := range []io.Reader{
		strings.NewReader(prefix + "later\n"),
		io.MultiReader(strings.NewReader(prefix), interruptedLogFixture{}),
	} {
		out, err := scanUnrangedJobLogExcerptFromWithin(t.Context(), body, 3, int64(len(prefix)))
		if err != nil || !out.Truncated || out.ResumeOffset != -1 || out.ScannedBytes != int64(len(prefix))-3 || out.TotalLines != 1 || out.Failures != 1 {
			t.Fatalf("unranged resume cap: %+v, %v", out, err)
		}
	}
}

func TestJobLogExcerptIgnoredHeadRangeCannotContinuePastCap(t *testing.T) {
	const prefix = "ok\nabc\n01234567890123456"
	const tail = "\n##[error] failed\n"
	const body = prefix + tail
	const limit int64 = int64(len(tail))
	var calls int
	read := func(_ context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: http.StatusPartialContent, Body: io.NopCloser(strings.NewReader(tail))}, 24, 24 + int64(len(tail)), nil
		}
		return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(body)), Body: io.NopCloser(strings.NewReader(body))}, 0, int64(len(body)), nil
	}
	out, err := readJobLogExcerptWithRangeWithin(t.Context(), &url.URL{}, read, limit)
	if err != nil || calls != 2 || !out.Truncated || out.ResumeOffset != -1 || out.Failures != 1 || out.TotalLines != 3 {
		t.Fatalf("unranged head cap and independent tail: %+v, %v, calls=%d", out, err, calls)
	}
}
