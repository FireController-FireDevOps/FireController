package reviewprovider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func jobLogFixture(lines int, failures map[int]string) string {
	var b strings.Builder
	for i := 0; i < lines; i++ {
		if text, ok := failures[i]; ok {
			fmt.Fprintf(&b, "%s\n", text)
		} else {
			fmt.Fprintf(&b, "2026-12-07T23:40:00Z line %d\n", i)
		}
	}
	return b.String()
}

func TestScanActionsJobLogKeepsEarliestAndLatestFailureWindowsAndTail(t *testing.T) {
	failures := map[int]string{}
	for i := 0; i < 10; i++ {
		failures[1000+i*1000] = fmt.Sprintf("##[error]failure %d", i)
	}
	failures[9500] = "> Task :service:spotlessJavaCheck FAILED " + strings.Repeat("x", 2000)
	log := jobLogFixture(12000, failures)
	got, err := ScanActionsJobLog(strings.NewReader(log), -1)
	if err != nil || got.TotalBytes != int64(len(log)) || got.TotalLines != 12000 || got.Failures != 11 || got.Truncated {
		t.Fatal(got.TotalBytes, got.TotalLines, got.Failures, err)
	}
	if len(got.Excerpts) != JobLogFirstExcerpts+JobLogLastExcerpts || len(got.MoreMarks) != 5 || len(got.Tail) != JobLogTailLines {
		t.Fatal(len(got.Excerpts), len(got.MoreMarks), len(got.Tail))
	}
	if !strings.Contains(got.Excerpts[0][JobLogContextBefore].Text, "failure 0") || !strings.Contains(got.Excerpts[5][JobLogContextBefore].Text, "failure 9") {
		t.Fatal("windows are not the earliest and latest failures")
	}
	for _, window := range got.Excerpts {
		for _, line := range window {
			if len(line.Text) > JobLogLineBytes+len("…") || !strings.HasPrefix(log[line.Offset:], strings.TrimSuffix(line.Text, "…")) {
				t.Fatal("line offset or cut is wrong", line.Offset)
			}
		}
	}
	if !strings.HasPrefix(log[got.MoreMarks[0]:], "##[error]failure 2") {
		t.Fatal("dropped window offset is not its failure line")
	}
}

func TestScanActionsJobLogPagesWholeLinesFromOffset(t *testing.T) {
	log := jobLogFixture(5000, nil)
	offset := int64(strings.Index(log, "line 100\n")) - int64(len("2026-12-07T23:40:00Z "))
	got, err := ScanActionsJobLog(strings.NewReader(log), offset)
	if err != nil || len(got.Page) == 0 || got.Page[0].Offset != offset || got.NextOffset <= offset || got.Excerpts != nil || got.Tail != nil {
		t.Fatal(got.NextOffset, err)
	}
	size := 0
	for _, line := range got.Page {
		size += len(line.Text) + 1
	}
	if size > JobLogPageBytes || !strings.HasPrefix(log[got.NextOffset:], "2026-12-07T23:40:00Z line ") {
		t.Fatal("page is not bounded whole lines", size)
	}
	end, _ := ScanActionsJobLog(strings.NewReader(log), int64(len(log))-10)
	if end.NextOffset != -1 {
		t.Fatal("last page should end the log")
	}
}

func TestReadActionsJobLogFollowsOneRedirectWithoutCredential(t *testing.T) {
	log := jobLogFixture(100, map[int]string{50: "##[error]Process completed with exit code 1."})
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repositories/20":
			_, _ = fmt.Fprint(w, `{"id":20,"full_name":"owner/repo","default_branch":"main"}`)
		case "/repos/owner/repo/actions/jobs/77/logs":
			if r.Header.Get("Authorization") != "Bearer synthetic-secret" {
				t.Error("API read without credential")
			}
			http.Redirect(w, r, server.URL+"/storage/job-logs.txt?sig=PRIVATE", http.StatusFound)
		case "/storage/job-logs.txt":
			if r.Header.Get("Authorization") != "" {
				t.Error("credential sent to log storage")
			}
			http.ServeContent(w, r, "job-logs.txt", time.Time{}, strings.NewReader(log))
		default:
			t.Error("unexpected read", r.URL.String())
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	got, err := testGitHub(server, "synthetic-secret").ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
	if err != nil || got.JobID != 77 || got.Failures != 1 || len(got.Excerpts) != 1 || got.TotalBytes != int64(len(log)) {
		t.Fatal(got, err)
	}
	if !testGitHub(server, "x").jobLogStorage(mustURL(t, "https://productionresultssa19.blob.core.windows.net/a")) || testGitHub(server, "x").jobLogStorage(mustURL(t, "https://evil.example/a")) || testGitHub(server, "x").jobLogStorage(mustURL(t, "http://x.blob.core.windows.net/a")) {
		t.Fatal("storage host check is wrong")
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	value, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func TestScanJobLogUnrangedPageStopsAtContinuation(t *testing.T) {
	line := strings.Repeat("x", 127) + "\n"
	log := strings.Repeat(line, 16<<10)
	for _, total := range []int64{int64(len(log)), -1} {
		body := strings.NewReader(log)
		out, err := scanJobLogPage(t.Context(), body, 0, total, 0, false)
		if err != nil || out.NextOffset != JobLogPageBytes || out.ResumeOffset != -1 ||
			!out.pageStopped || out.Truncated || len(out.Page) == 0 {
			t.Fatalf("page: %+v, %v", out, err)
		}
		if consumed := len(log) - body.Len(); consumed > 128<<10 {
			t.Fatalf("page read %d bytes", consumed)
		}
		if total >= 0 && (out.TotalBytesUnknown || out.StorageTotalBytes == nil || *out.StorageTotalBytes != total) ||
			total < 0 && (!out.TotalBytesUnknown || out.StorageTotalBytes != nil) {
			t.Fatalf("storage size: %+v", out)
		}
	}
}

func TestScanActionsJobLogUnrangedPagePrefixKeepsExactCoverage(t *testing.T) {
	const preceding = "earlier line\r\n"
	const visible = "show this\n"
	const trailing = "last line"
	build := func(lines int) (string, int64) {
		prefix := strings.Repeat(preceding, lines)
		return prefix + visible + trailing, int64(len(prefix))
	}
	check := func(lines int) float64 {
		log, offset := build(lines)
		return testing.AllocsPerRun(3, func() {
			got, err := scanJobLogPage(t.Context(), strings.NewReader(log), 0, int64(len(log)), offset, false)
			if err != nil || got.NextOffset != -1 || got.TotalLines != int64(lines)+2 ||
				got.TotalBytes != int64(len(log)) || got.ScannedBytes != int64(len(log)) ||
				len(got.Page) != 2 || got.Page[0] != (ActionsJobLogLine{offset, "show this", false}) ||
				got.Page[1] != (ActionsJobLogLine{offset + int64(len(visible)), trailing, false}) {
				t.Fatalf("unranged page with %d preceding lines: %+v, %v", lines, got, err)
			}
		})
	}
	short, long := check(1), check(4096)
	if long > short+2 {
		t.Fatalf("discarded prefix allocations scale with lines: short=%.0f long=%.0f", short, long)
	}
}

// logStorage serves a job log with byte ranges; slowHead makes any range that
// starts at byte 0 of a log bigger than the tail read hang until canceled.
func logStorage(t *testing.T, log string, slowHead bool) (*GitHub, func()) {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repositories/20":
			_, _ = fmt.Fprint(w, `{"id":20,"full_name":"owner/repo","default_branch":"main"}`)
		case "/repos/owner/repo/actions/jobs/77/logs":
			http.Redirect(w, r, server.URL+"/storage/job-logs.txt", http.StatusFound)
		case "/storage/job-logs.txt":
			if slowHead && strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %s/%d", strings.TrimPrefix(r.Header.Get("Range"), "bytes="), len(log)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte(log[:1000]))
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
				r.Header.Del("Range") // like Azure Blob storage: no suffix ranges
			}
			http.ServeContent(w, r, "job-logs.txt", time.Time{}, strings.NewReader(log))
		default:
			http.NotFound(w, r)
		}
	}))
	return testGitHub(server, "synthetic-secret"), server.Close
}

func TestReadActionsJobLogScansTheEndFirstAndJoinsTheStartExactly(t *testing.T) {
	failures := map[int]string{100: "##[error]early failure", 30000: "FAILURE: Build failed with an exception."}
	log := jobLogFixture(30100, failures) // about 1.1 MiB: start and end ranges both read
	big := strings.Repeat("2026-12-07T23:40:00Z padding line for a big log\n", 60000)
	log = log[:len(log)/2] + big + log[len(log)/2:]
	g, stop := logStorage(t, log, false)
	defer stop()
	got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
	if err != nil || got.ResumeOffset != -1 || got.TotalBytes != int64(len(log)) || got.ScannedBytes != int64(len(log)) || got.Failures != 2 || len(got.Excerpts) != 2 {
		t.Fatal(got.ResumeOffset, got.TotalBytes, got.ScannedBytes, got.Failures, len(got.Excerpts), err)
	}
	if !strings.Contains(got.Excerpts[0][JobLogContextBefore].Text, "early failure") || !strings.Contains(got.Excerpts[1][JobLogContextBefore].Text, "Build failed") || !strings.HasSuffix(log, got.Tail[len(got.Tail)-1].Text+"\n") {
		t.Fatal("excerpts or tail are wrong")
	}
	for _, window := range got.Excerpts {
		for _, line := range window {
			if !strings.HasPrefix(log[line.Offset:], line.Text) {
				t.Fatal("offset drift at", line.Offset)
			}
		}
	}
}

func TestReadActionsJobLogReturnsTheEndAndAResumeOffsetWhenTheStartIsSlow(t *testing.T) {
	jobLogReadLimit, jobLogTailLimit = time.Second, 500*time.Millisecond
	defer func() { jobLogReadLimit, jobLogTailLimit = 14*time.Second, 6*time.Second }()
	log := strings.Repeat("2026-12-07T23:40:00Z early line\n", 100000) + "##[error]Process completed with exit code 1.\n"
	g, stop := logStorage(t, log, true)
	defer stop()
	got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
	if err != nil || got.Failures != 1 || len(got.Excerpts) != 1 || got.ResumeOffset < 0 || got.ResumeOffset > 1000 || got.TotalBytes != int64(len(log)) {
		t.Fatal(got.Failures, len(got.Excerpts), got.ResumeOffset, got.TotalBytes, err)
	}
	// Resuming scans the unscanned middle for failures from that offset.
	middle := int(got.ResumeOffset)
	if middle == 0 || log[middle-1] != '\n' {
		t.Fatal("resume offset is not after a whole scanned line:", middle)
	}
	resumed, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, int64(middle))
	if err != nil || resumed.ResumeOffset != -1 || resumed.Failures != 1 || resumed.TotalBytes != int64(len(log)) || resumed.ScannedBytes != int64(len(log)-middle) {
		t.Fatal(resumed.ResumeOffset, resumed.Failures, resumed.ScannedBytes, err)
	}
}

func TestReadActionsJobLogPagesWithARangeFromAnyOffset(t *testing.T) {
	log := jobLogFixture(200000, nil) // about 7 MiB
	g, stop := logStorage(t, log, false)
	defer stop()
	offset := int64(strings.Index(log, "line 150000\n")) - int64(len("2026-12-07T23:40:00Z "))
	got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, offset, -1)
	if err != nil || len(got.Page) == 0 || got.Page[0].Offset != offset || got.NextOffset <= offset || got.TotalBytes != int64(len(log)) {
		t.Fatal(got.NextOffset, got.TotalBytes, err)
	}
	if !strings.HasPrefix(log[got.NextOffset:], "2026-12-07T23:40:00Z line ") {
		t.Fatal("next offset is not a line start")
	}
	end, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, int64(len(log)), -1)
	if err != nil || len(end.Page) != 0 || end.NextOffset != -1 {
		t.Fatal("reading past the end should be an empty last page", end.NextOffset, err)
	}
}

func TestReadActionsJobLogRequiresExactRepositoryBeforeSignedStorage(t *testing.T) {
	for _, movedAt := range []int{1, 2} {
		t.Run(fmt.Sprint(movedAt), func(t *testing.T) {
			var server *httptest.Server
			var metadata, redirect, storage int
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repositories/20":
					metadata++
					if metadata >= movedAt {
						_, _ = fmt.Fprint(w, `{"id":20,"full_name":"owner/renamed","default_branch":"main"}`)
					} else {
						_, _ = fmt.Fprint(w, `{"id":20,"full_name":"owner/repo","default_branch":"main"}`)
					}
				case "/repos/owner/repo/actions/jobs/77/logs":
					redirect++
					http.Redirect(w, r, server.URL+"/storage/job-logs.txt", http.StatusFound)
				case "/storage/job-logs.txt":
					storage++
					_, _ = fmt.Fprint(w, "ordinary job log")
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			got, err := testGitHub(server, "fixture").ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
			server.Close()
			if err == nil || got.JobID != 0 || metadata != movedAt || redirect != movedAt-1 || storage != 0 {
				t.Fatalf("moved binding was trusted: job=%d err=%v reads=%d/%d/%d", got.JobID, err, metadata, redirect, storage)
			}
		})
	}
}

func TestScanJobLogPageUnknownSizeInterruptedKeepsContinuation(t *testing.T) {
	const prefix = "first line\nsecond line\n"
	for _, tc := range []struct {
		name        string
		total       int64
		interrupted bool
		want        int64
	}{
		{"unknown-size interrupted", -1, true, int64(len(prefix))},
		{"unknown-size EOF", -1, false, -1},
		{"known-size interrupted", int64(len(prefix)) + 10, true, int64(len(prefix))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var body io.Reader = strings.NewReader(prefix)
			if tc.interrupted {
				body = io.MultiReader(body, iotest.ErrReader(io.ErrUnexpectedEOF))
			}
			out, err := scanJobLogPage(t.Context(), body, 0, tc.total, 0, false)
			if err != nil || len(out.Page) != 2 || out.NextOffset != tc.want || out.ResumeOffset != -1 {
				t.Fatalf("page lines=%d next=%d resume=%d err=%v", len(out.Page), out.NextOffset, out.ResumeOffset, err)
			}
		})
	}
}

func TestScanJobLogPageWindow(t *testing.T) {
	const offset int64 = 17
	cases := []struct {
		name, body string
		extra      int64
		wantOffset int64
		wantLines  int
		wantErr    error
	}{
		{"overlong", strings.Repeat("x", jobLogPageRead) + "\nend\n", 0, -1, 0, ErrJobLogLineExceedsPageWindow},
		{"one complete line before cut", "ok\n" + strings.Repeat("x", jobLogPageRead), 1, offset + 3, 1, nil},
		{"exact EOF", strings.Repeat("x", jobLogPageRead), 0, -1, 1, nil},
		{"short response", "partial", jobLogPageRead, offset, 0, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.NewReader(tc.body)
			out, err := scanJobLogPage(context.Background(), body, offset, offset+int64(len(tc.body))+tc.extra, offset, true)
			if err != tc.wantErr || out.NextOffset != tc.wantOffset || out.ResumeOffset != -1 || len(out.Page) != tc.wantLines {
				t.Fatalf("err=%v next=%d resume=%d lines=%d", err, out.NextOffset, out.ResumeOffset, len(out.Page))
			}
			if consumed := len(tc.body) - body.Len(); consumed != min(len(tc.body), jobLogPageRead) {
				t.Fatalf("consumed %d bytes", consumed)
			}
		})
	}
}

func TestScanJobLogPageDoesNotOfferCursorBeforeRequestedOffset(t *testing.T) {
	const offset int64 = 12
	const prefix = "ok\nlater\n"
	// An unranged read can stop at a bounded prefix before reaching offset.
	out, err := scanJobLogPage(t.Context(), strings.NewReader(prefix), 0, 30, offset, false)
	if err != nil || len(out.Page) != 0 || out.NextOffset != -1 || out.ResumeOffset != -1 ||
		out.TotalBytes != int64(len(prefix)) || out.ScannedBytes != int64(len(prefix)) || out.TotalLines != 2 {
		t.Fatalf("unreached page: %+v, %v", out, err)
	}
}

func TestReadActionsJobLogDoesNotDoubleCountTailWhenPrefixRangeIsIgnored(t *testing.T) {
	const contents = "##[error] head\nhead context\nfolded first tail line\n##[error] tail\nend\n"
	tailStart := int64(strings.Index(contents, "folded"))
	tailFirst := int64(strings.Index(contents, "##[error] tail"))
	for _, honorRange := range []bool{true, false} {
		t.Run(fmt.Sprintf("honor prefix range=%v", honorRange), func(t *testing.T) {
			var ranges []string
			read := func(_ context.Context, _ *url.URL, rangeSpec string) (*http.Response, int64, int64, error) {
				ranges = append(ranges, rangeSpec)
				switch len(ranges) {
				case 1:
					return &http.Response{StatusCode: http.StatusPartialContent, Body: io.NopCloser(strings.NewReader(contents[tailStart:]))}, tailStart, int64(len(contents)), nil
				case 2:
					if honorRange {
						return &http.Response{StatusCode: http.StatusPartialContent, Body: io.NopCloser(strings.NewReader(contents[:tailFirst]))}, 0, int64(len(contents)), nil
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(contents))}, 0, int64(len(contents)), nil
				default:
					t.Fatalf("unexpected extra diagnostic read: %q", rangeSpec)
					return nil, 0, 0, nil
				}
			}
			got, err := readJobLogExcerptWithRange(t.Context(), &url.URL{}, read)
			if len(ranges) != 2 || ranges[0] != fmt.Sprintf("bytes=-%d", jobLogTailBytes+1) || ranges[1] != fmt.Sprintf("bytes=0-%d", tailFirst-1) {
				t.Fatalf("unexpected ranges: %v", ranges)
			}
			if err != nil || got.Failures != 2 || got.TotalLines != 5 ||
				got.ScannedBytes != int64(len(contents)) || got.ResumeOffset != -1 ||
				len(got.Tail) != 5 || got.Tail[0].Offset != 0 || got.Tail[3].Offset != tailFirst {
				t.Fatalf("invalid disjoint summary: %+v, %v", got, err)
			}
		})
	}
}

func TestScanActionsJobLogDetectsMarkersBeyondPreviewAndAcrossChunks(t *testing.T) {
	for _, prefix := range []int{900, (64 << 10) - 3} {
		log := "before\n" + strings.Repeat("x", prefix) + "##[error] task failed\nafter\n"
		got, err := ScanActionsJobLog(strings.NewReader(log), -1)
		if err != nil || got.Failures != 1 || len(got.Excerpts) != 1 ||
			len(got.Excerpts[0]) != 3 || got.Excerpts[0][1].Offset != 7 ||
			got.Excerpts[0][1].Text != strings.Repeat("x", JobLogLineBytes)+"…" {
			t.Fatalf("prefix=%d excerpts=%+v failures=%d err=%v", prefix, got.Excerpts, got.Failures, err)
		}
	}
}
