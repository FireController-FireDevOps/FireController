package reviewprovider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func readLogFixture(t *testing.T, log string, scanFrom int64) ActionsJobLog {
	t.Helper()
	g, stop := logStorage(t, log, false)
	defer stop()
	got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, scanFrom)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The end of the log is read on its own first. What it lacks comes from the
// start once both reads meet.
func TestJobLogExcerptCombinesBothReads(t *testing.T) {
	long := "FAILURE: " + strings.Repeat("x", 3<<20)
	if got := readLogFixture(t, long, -1); got.TotalLines != 1 || got.Failures != 1 || len(got.Tail) != 1 || got.ResumeOffset != -1 || got.ScannedBytes != int64(len(long)) {
		t.Errorf("one unfinished line longer than the end read: lines %d failures %d tail %d resume %d", got.TotalLines, got.Failures, len(got.Tail), got.ResumeOffset)
	}

	short := strings.Repeat("short\n", 45) + strings.Repeat(strings.Repeat("y", 512<<10)+"\n", 6)
	if got := readLogFixture(t, short, -1); got.TotalLines != 51 || len(got.Tail) != JobLogTailLines || got.Tail[0].Offset != 11*6 {
		t.Errorf("tail across both reads: lines %d tail %d", got.TotalLines, len(got.Tail))
	}

	var early strings.Builder
	var offsets []int64
	for range 8 {
		offsets = append(offsets, int64(early.Len()))
		early.WriteString("##[error]early\n" + strings.Repeat("quiet\n", 60))
	}
	early.WriteString(strings.Repeat("quiet\n", 500000))
	got := readLogFixture(t, early.String(), -1)
	var kept []int64
	for _, window := range got.Excerpts {
		kept = append(kept, FirstJobLogFailure(window))
	}
	if got.Failures != 8 || !slices.Equal(kept, []int64{offsets[0], offsets[1], offsets[4], offsets[5], offsets[6], offsets[7]}) || !slices.Equal(got.MoreMarks, offsets[2:4]) {
		t.Errorf("windows of early failures: %v marks %v", kept, got.MoreMarks)
	}
}

func TestJobLogResumeInsideALineSkipsItsRest(t *testing.T) {
	const log = "before\nleft##[error] fail\nafter\n"
	for from, want := range map[int64]int64{0: 0, 7: 7, 9: 26} {
		got := readLogFixture(t, log, from)
		if got.Tail[0].Offset != want || got.ResumeOffset != -1 || (got.Failures == 1) != (from <= 7) {
			t.Errorf("scan from %d: %+v", from, got.Tail)
		}
	}
}

type failingBody struct{ io.Reader }

func (b failingBody) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = errors.New("connection lost")
	}
	return n, err
}

func TestJobLogEndReadCutShortResumesFromTheUnreadStart(t *testing.T) {
	read := func(_ context.Context, _ *url.URL, _ string) (*http.Response, int64, int64, error) {
		return &http.Response{StatusCode: http.StatusPartialContent, Body: io.NopCloser(failingBody{strings.NewReader("part\nwhole line\n")})}, 1000, 5000, nil
	}
	got, err := readJobLogExcerptWithRange(t.Context(), &url.URL{}, read)
	if err != nil || got.ResumeOffset != 0 || len(got.Tail) != 1 {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestJobLogLongLineKeepsItsMarkWhenCutInsideCarriageReturns(t *testing.T) {
	got := readLogFixture(t, strings.Repeat("x", JobLogLineBytes)+strings.Repeat("\r", JobLogLineBytes)+"Z\n", 0)
	if text := got.Tail[0].Text; !strings.HasSuffix(text, "…") {
		t.Fatal("omitted text is not marked")
	}
}

func TestJobLogPageStartsAtAWholeLine(t *testing.T) {
	g, stop := logStorage(t, "alpha\nbeta\n", false)
	defer stop()
	for offset, want := range map[int64]int64{0: 0, 2: 6, 6: 6} {
		got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, offset, -1)
		if err != nil || len(got.Page) == 0 || got.Page[0].Offset != want || got.NextOffset != -1 {
			t.Errorf("page from %d: %+v, %v", offset, got.Page, err)
		}
	}
}

func TestJobLogBodyEndingBeforeItsRangeIsNotComplete(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-99/100")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "ok\n")
		w.(http.Flusher).Flush() // no declared length
	}))
	defer server.Close()
	location, _ := url.Parse(server.URL)
	if got, err := readJobLogExcerpt(t.Context(), location); err != nil || got.ResumeOffset != 3 {
		t.Errorf("excerpt: %+v, %v", got, err)
	}
	if got, err := readJobLogPage(t.Context(), location, 0); err != nil || got.NextOffset != 3 {
		t.Errorf("page: %+v, %v", got, err)
	}
}

func TestJobLogRangeMustCoverTheRequest(t *testing.T) {
	for _, tc := range []struct {
		spec, content, body string
		status              int
		ok                  bool
	}{
		{"bytes=0-2", "bytes 0-2/100", "abc", http.StatusPartialContent, true},
		{"bytes=97-200", "bytes 97-99/100", "abc", http.StatusPartialContent, true},
		{"bytes=97-", "bytes 97-99/100", "abc", http.StatusPartialContent, true},
		{"bytes=-3", "bytes 97-99/100", "abc", http.StatusPartialContent, true},
		{"bytes=100-", "bytes */100", "", http.StatusRequestedRangeNotSatisfiable, true},
		{"bytes=-3", "bytes */0", "", http.StatusRequestedRangeNotSatisfiable, true},
		{"bytes=0-2", "bytes 50-52/100", "abc", http.StatusPartialContent, false},
		{"bytes=0-9", "bytes 0-2/100", "abc", http.StatusPartialContent, false},
		{"bytes=0-99", "bytes 0-99/100", "ok\n", http.StatusPartialContent, false},
		{"bytes=0-2", "bytes */100", "", http.StatusRequestedRangeNotSatisfiable, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Range", tc.content)
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		location, _ := url.Parse(server.URL)
		response, _, _, err := jobLogRange(t.Context(), location, tc.spec)
		if (err == nil) != tc.ok {
			t.Errorf("%s answered by %q: %v", tc.spec, tc.content, err)
		}
		if response != nil {
			response.Body.Close()
		}
		server.Close()
	}
}

func TestJobLogChunkedRangeMustEndAtDeclaredByte(t *testing.T) {
	for _, extra := range []string{"", "FAILURE: extra\n"} {
		t.Run(map[bool]string{true: "overlong", false: "exact"}[extra != ""], func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Range", "bytes 0-2/3")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = io.WriteString(w, "ok\n")
				w.(http.Flusher).Flush()
				_, _ = io.WriteString(w, extra)
			}))
			defer server.Close()
			location, _ := url.Parse(server.URL)
			check := func(name string, got ActionsJobLog, err error) {
				t.Helper()
				if extra != "" {
					var bad *Error
					if !errors.As(err, &bad) || bad.Code != "provider_invalid_response" || got.ScannedBytes != 0 || got.Failures != 0 {
						t.Errorf("%s accepted an overlong range: %+v, %v", name, got, err)
					}
				} else if err != nil || got.TotalBytes != 3 || got.ScannedBytes != 3 || got.TotalLines != 1 || got.Failures != 0 {
					t.Errorf("%s lost an exact range: %+v, %v", name, got, err)
				}
			}
			got, err := readJobLogExcerpt(t.Context(), location)
			check("excerpt", got, err)
			got, err = readJobLogPage(t.Context(), location, 0)
			check("page", got, err)
			got, err = readJobLogExcerptFrom(t.Context(), location, 0)
			check("resume", got, err)
		})
	}
}

func TestJobLogRejectsOverlongPrefixAfterValidTail(t *testing.T) {
	read := func(_ context.Context, _ *url.URL, spec string) (*http.Response, int64, int64, error) {
		start, text := int64(2), "\nend\n"
		if strings.HasPrefix(spec, "bytes=0-") {
			start, text = 0, "ok\nextra"
		}
		body := &jobLogRangeBody{ReadCloser: io.NopCloser(strings.NewReader(text)), left: 3}
		if start != 0 {
			body.left = 5
		}
		return &http.Response{StatusCode: http.StatusPartialContent, Body: body}, start, 7, nil
	}
	got, err := readJobLogExcerptWithRange(t.Context(), &url.URL{}, read)
	if err == nil || len(got.Tail) != 0 {
		t.Fatalf("overlong prefix: %+v, %v", got, err)
	}
}
