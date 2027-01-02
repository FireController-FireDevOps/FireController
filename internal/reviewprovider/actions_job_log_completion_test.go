package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func ordinaryJobLogFixture(body string, length int64, major int, transfer ...string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)),
		ContentLength: length, ProtoMajor: major, TransferEncoding: transfer}
}

func TestJobLogTailTimeoutKeepsBoundedHeadFallback(t *testing.T) {
	old := jobLogTailLimit
	jobLogTailLimit = 5 * time.Millisecond
	t.Cleanup(func() { jobLogTailLimit = old })
	for _, failFallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "available", true: "unavailable"}[failFallback], func(t *testing.T) {
			parent, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			calls := 0
			read := func(ctx context.Context, _ *url.URL, spec string) (*http.Response, int64, int64, error) {
				calls++
				if calls == 1 {
					<-ctx.Done()
					return nil, 0, 0, ctx.Err()
				}
				got, _ := ctx.Deadline()
				want, _ := parent.Deadline()
				if calls != 2 || spec != "bytes=0-" || got != want || ctx.Err() != nil {
					t.Fatal("fallback escaped the remaining parent scope", calls, spec, got, want, ctx.Err())
				}
				if failFallback {
					return nil, 0, 0, errors.New("synthetic unavailable")
				}
				return ordinaryJobLogFixture("ok\n", 3, 1), 0, 3, nil
			}
			got, err := readJobLogExcerptWithRangeWithin(parent, &url.URL{}, read, 8)
			if failFallback {
				if err == nil || calls != 2 {
					t.Fatal("fallback missing or unexpectedly succeeded", got, err, calls)
				}
			} else if err != nil || calls != 2 || got.TotalLines != 1 || got.TotalBytes != 3 || got.ResumeOffset != -1 {
				t.Fatal("available head read was lost", got, err, calls)
			}
		})
	}
}

func TestJobLogExplicitTailRetryHandlesUnsatisfiedRange(t *testing.T) {
	for _, total := range []int64{0, 5} {
		calls := 0
		read := func(_ context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
			calls++
			if calls == 1 {
				return ordinaryJobLogFixture("", jobLogTailBytes+10, 1), 0, jobLogTailBytes + 10, nil
			}
			return &http.Response{StatusCode: http.StatusRequestedRangeNotSatisfiable,
				Body: io.NopCloser(strings.NewReader("storage error\n"))}, total, total, nil
		}
		got, err := readJobLogExcerptWithRange(t.Context(), &url.URL{}, read)
		if calls != 2 || total == 0 && (err != nil || got.TotalLines != 0 || got.TotalBytes != 0 || len(got.Tail) != 0) ||
			total != 0 && err == nil {
			t.Fatal("unsatisfied range was scanned as log data", got, err, calls)
		}
	}
}

func TestJobLogExcerptUnframedEOFIsIncomplete(t *testing.T) {
	const body = "ok\nunfinished"
	for _, tc := range []struct {
		name     string
		response *http.Response
		complete bool
	}{
		{"close-delimited", ordinaryJobLogFixture(body, -1, 1), false},
		{"length", ordinaryJobLogFixture(body, int64(len(body)), 1), true},
		{"chunked", ordinaryJobLogFixture(body, -1, 1, "chunked"), true},
		{"HTTP2", ordinaryJobLogFixture(body, -1, 2), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
				return tc.response, 0, tc.response.ContentLength, nil
			}
			got, err := readJobLogExcerptWithRange(t.Context(), &url.URL{}, read)
			if err != nil {
				t.Fatal(err)
			}
			if tc.complete {
				if got.TotalLines != 2 || got.TotalBytes != int64(len(body)) || got.ResumeOffset != -1 || got.TotalBytesUnknown {
					t.Fatal("framed result lost completeness", got)
				}
			} else if got.TotalLines != 1 || got.TotalBytes != 3 || got.ResumeOffset != 3 || !got.TotalBytesUnknown {
				t.Fatal("unframed close claimed completeness", got)
			}
		})
	}
}

func TestJobLogTailDoesNotFallbackAfterParentCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	read := func(ctx context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
		calls++
		cancel()
		return nil, 0, 0, ctx.Err()
	}
	if got, err := readJobLogExcerptWithRangeWithin(parent, &url.URL{}, read, 8); err == nil || calls != 1 {
		t.Fatal("canceled parent performed fallback", got, err, calls)
	}
}

func TestJobLogPageAndResumeKeepUnframedEOFIncomplete(t *testing.T) {
	const body = "ok\nunfinished"
	for _, tc := range []struct {
		name     string
		length   int64
		major    int
		transfer []string
		complete bool
	}{
		{"close-delimited", -1, 1, nil, false},
		{"length", int64(len(body)), 1, nil, true},
		{"chunked", -1, 1, []string{"chunked"}, true},
		{"HTTP2", -1, 2, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := func() *http.Response {
				return ordinaryJobLogFixture(body, tc.length, tc.major, tc.transfer...)
			}
			page, err := scanJobLogPageResponse(t.Context(), response(), 0, tc.length, 0, 64)
			if err != nil {
				t.Fatal(err)
			}
			read := func(_ context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
				return response(), 0, tc.length, nil
			}
			resume, err := readJobLogExcerptFromRangeWithin(t.Context(), &url.URL{}, 0, 64, read)
			if err != nil {
				t.Fatal(err)
			}
			if tc.complete {
				if len(page.Page) != 2 || page.NextOffset != -1 || page.TotalBytesUnknown ||
					resume.TotalLines != 2 || resume.ResumeOffset != -1 || resume.TotalBytesUnknown {
					t.Fatal("framed result lost completeness", page, resume)
				}
			} else if len(page.Page) != 1 || page.NextOffset != 3 || !page.TotalBytesUnknown ||
				resume.TotalLines != 1 || resume.ResumeOffset != 3 || !resume.TotalBytesUnknown {
				t.Fatal("unframed close claimed completeness", page, resume)
			}
		})
	}
}

func TestJobLogUnframedPrefixDoesNotResumeBeyondCap(t *testing.T) {
	const body = "ok\nunfinished"
	page, err := scanJobLogPageResponse(t.Context(), ordinaryJobLogFixture(body, -1, 1), 0, -1, 0, 3)
	if err != nil || !page.Truncated || !page.TotalBytesUnknown || page.NextOffset != -1 || len(page.Page) != 1 {
		t.Fatal("page advanced beyond absolute prefix cap", page, err)
	}
	read := func(_ context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
		return ordinaryJobLogFixture(body, -1, 1), 0, -1, nil
	}
	resume, err := readJobLogExcerptFromRangeWithin(t.Context(), &url.URL{}, 0, 3, read)
	if err != nil || !resume.Truncated || !resume.TotalBytesUnknown || resume.ResumeOffset != -1 || resume.TotalLines != 1 {
		t.Fatal("resume advanced beyond absolute prefix cap", resume, err)
	}
	excerpt, err := readJobLogExcerptWithRangeWithin(t.Context(), &url.URL{}, read, 3)
	if err != nil || !excerpt.Truncated || !excerpt.TotalBytesUnknown || excerpt.ResumeOffset != -1 || excerpt.TotalLines != 1 {
		t.Fatal("excerpt advanced beyond absolute prefix cap", excerpt, err)
	}
}

type tailDeadlineFixture struct {
	ctx    context.Context
	prefix string
}

func (b *tailDeadlineFixture) Read(p []byte) (int, error) {
	if b.prefix != "" {
		n := copy(p, b.prefix)
		b.prefix = b.prefix[n:]
		return n, nil
	}
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func TestJobLogTailBodyTimeoutChargesConsumedBytesBeforeFallback(t *testing.T) {
	old := jobLogTailLimit
	jobLogTailLimit = 5 * time.Millisecond
	t.Cleanup(func() { jobLogTailLimit = old })
	parent, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	calls := 0
	read := func(ctx context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: http.StatusOK, ContentLength: -1, ProtoMajor: 1,
				Body: io.NopCloser(&tailDeadlineFixture{ctx: ctx, prefix: "x"})}, 0, -1, nil
		}
		// Eight bytes overall: one was consumed by the deadline-limited tail,
		// so only the first seven can supply complete lines from the fallback.
		return ordinaryJobLogFixture("ok\nabcde", 8, 1), 0, 8, nil
	}
	got, err := readJobLogExcerptWithRangeWithin(parent, &url.URL{}, read, 8)
	if err != nil || calls != 2 || !got.Truncated || got.TotalLines != 1 || got.ScannedBytes != 3 || got.ResumeOffset != -1 {
		t.Fatal("fallback did not preserve the remaining raw-byte allowance", got, err, calls)
	}
}
