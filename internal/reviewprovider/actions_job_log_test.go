package reviewprovider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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

func TestScanJobLogHeadCompletePartialAndBoundedFullResponse(t *testing.T) {
	const prefix = "one\n"
	const suffix = "two\n"
	for _, tc := range []struct {
		name   string
		status int
		body   func() io.ReadCloser
	}{
		{"partial", http.StatusPartialContent, func() io.ReadCloser {
			return &jobLogRangeBody{body: io.NopCloser(strings.NewReader(prefix)), remaining: int64(len(prefix)), framed: true}
		}},
		{"full", http.StatusOK, func() io.ReadCloser {
			return io.NopCloser(strings.NewReader(prefix + suffix))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.body()
			defer body.Close()
			got, end := scanJobLogHead(&http.Response{StatusCode: tc.status, Body: body}, int64(len(prefix)), true)
			if end != int64(len(prefix)) || got.TotalLines != 1 || got.Truncated {
				t.Fatalf("expected exactly the verified prefix, got %+v, end %d", got, end)
			}
			if rangeBody, ok := body.(*jobLogRangeBody); ok && rangeBody.terminal != io.EOF {
				t.Fatal("partial body did not verify its EOF")
			}
		})
	}
}

func TestScanActionsJobLogKeepsEarliestAndLatestFailureWindowsAndTail(t *testing.T) {
	failures := map[int]string{}
	for i := 0; i < 10; i++ {
		failures[1000+i*1000] = fmt.Sprintf("##[error]failure %d", i)
	}
	failures[3000] = strings.Repeat("prefix ", 65) + "##[error]late marker"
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
	if got.MoreMarks[0] != int64(strings.Index(log, failures[3000])) {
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
			fmt.Fprint(w, `{"id":20,"full_name":"owner/repo","default_branch":"main"}`)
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

// logStorage serves a job log with byte ranges; slowHead makes any range that
// starts at byte 0 of a log bigger than the tail read hang until canceled.
func logStorage(t *testing.T, log string, slowHead bool) (*GitHub, func()) {
	t.Helper()
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "\"fixture-log\"")
		switch r.URL.Path {
		case "/repositories/20":
			fmt.Fprint(w, `{"id":20,"full_name":"owner/repo","default_branch":"main"}`)
		case "/repos/owner/repo/actions/jobs/77/logs":
			http.Redirect(w, r, server.URL+"/storage/job-logs.txt", http.StatusFound)
		case "/storage/job-logs.txt":
			if slowHead && strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
				// Declare the full requested head interval, then send only a
				// prefix. The reader must reach its deadline, not range EOF.
				through, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Range"), "bytes=0-"))
				if err != nil || through < 1000 || through >= len(log) {
					t.Errorf("expected a head range larger than the delivered prefix, got %q", r.Header.Get("Range"))
					http.Error(w, "bad fixture range", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", through, len(log)))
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
	if len(got.ExcerptFailureOffsets) != 2 ||
		got.ExcerptFailureOffsets[0] != int64(strings.Index(log, failures[100])) ||
		got.ExcerptFailureOffsets[1] != int64(strings.Index(log, failures[30000])) {
		t.Fatalf("incorrect exact failure offsets: %v", got.ExcerptFailureOffsets)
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
	started := time.Now()
	got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
	if elapsed := time.Since(started); elapsed < jobLogReadLimit {
		t.Fatalf("head read returned before the overall deadline: %s", elapsed)
	}
	if err != nil || got.Failures != 1 || len(got.Excerpts) != 1 || got.ResumeOffset != 0 || got.TotalBytes != int64(len(log)) {
		t.Fatal(got.Failures, len(got.Excerpts), got.ResumeOffset, got.TotalBytes, err)
	}
	// An incomplete 206 provides no verified prefix. Resume from the
	// beginning once storage can deliver the whole requested range.
	middle := got.ResumeOffset
	recovered, stopRecovered := logStorage(t, log, false)
	defer stopRecovered()
	resumed, err := recovered.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, middle)
	if err != nil || resumed.ResumeOffset != -1 || resumed.Failures != 1 || resumed.TotalBytes != int64(len(log)) || resumed.ScannedBytes != int64(len(log))-middle {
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

func TestReadActionsJobLogUsesActualPageRangeEnd(t *testing.T) {
	const log = "complete line\nsecond line"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(log)-3, len(log)))
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, log[:len(log)-2])
	}))
	defer server.Close()
	got, err := readJobLogPage(t.Context(), mustURL(t, server.URL), 0)
	if err != nil || len(got.Page) != 1 || got.Page[0].Text != "complete line" || got.NextOffset != int64(len("complete line\n")) {
		t.Fatalf("page=%+v err=%v", got, err)
	}
}

func TestReadActionsJobLogPagesPastOversizedLine(t *testing.T) {
	long := strings.Repeat("x", 2*jobLogPageRead+10) + "\n"
	log := long + "next line\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
	}))
	defer server.Close()
	location := mustURL(t, server.URL)
	var offset int64
	for _, want := range []int64{jobLogPageRead, 2*jobLogPageRead - 1} {
		got, err := readJobLogPage(t.Context(), location, offset)
		if err != nil || !got.Truncated || got.TotalLines != 0 || len(got.Page) != 0 || got.NextOffset != want || got.TotalBytes != int64(len(log)) {
			t.Fatalf("offset=%d page=%+v err=%v", offset, got, err)
		}
		offset = got.NextOffset
	}
	got, err := readJobLogPage(t.Context(), location, offset)
	if err != nil || got.Truncated || got.TotalLines != 1 || got.NextOffset != -1 || len(got.Page) != 1 ||
		got.Page[0].Offset != int64(len(long)) || got.Page[0].Text != "next line" {
		t.Fatalf("following page=%+v err=%v", got, err)
	}
}

func TestReadActionsJobLogLimitsAnUnrangedHeadAndKeepsFirstFailureMarks(t *testing.T) {
	failures := map[int]string{
		100: "##[error]first", 200: "##[error]second",
		300:   strings.Repeat("prefix ", 65) + "##[error]marker",
		90000: "##[error]last",
	}
	log := jobLogFixture(92000, failures)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "\"fixture-log\"")
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			r.Header.Del("Range")
		}
		http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
	}))
	defer server.Close()
	got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
	if err != nil || got.TotalLines != 92000 || got.ScannedBytes != int64(len(log)) ||
		got.Failures != 4 || got.ResumeOffset != -1 ||
		len(got.Excerpts) != 4 || len(got.MoreMarks) != 0 || got.Excerpts[2][JobLogContextBefore].Offset != int64(strings.Index(log, failures[300])) {
		t.Fatalf("lines=%d bytes=%d failures=%d resume=%d marks=%v err=%v", got.TotalLines, got.ScannedBytes, got.Failures, got.ResumeOffset, got.MoreMarks, err)
	}
}

func TestReadActionsJobLogDoesNotJoinAnUnvalidatedHead(t *testing.T) {
	log := jobLogFixture(90000, map[int]string{0: "##[error] head mark"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
			w.Header().Set("ETag", "\"fixture-log\"")
			http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
			return
		}
		// Same fixture bytes, but the independent full stream has no
		// validator or length. It cannot fill the prior suffix's head gap.
		w.(http.Flusher).Flush()
		fmt.Fprint(w, log)
	}))
	defer server.Close()
	got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
	if err != nil || got.ResumeOffset != 0 || got.TotalBytes != -1 || !got.Truncated ||
		got.Failures != 0 || len(got.Tail) == 0 || got.ScannedBytes >= int64(len(log)) {
		t.Fatalf("unvalidated head contributed to log proof: %+v, %v", got, err)
	}
}

func TestReadActionsJobLogInterruptedTailResumesAtEarliestGap(t *testing.T) {
	log := jobLogFixture(90000, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "\"fixture-log\"")
		if !strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
			http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
			return
		}
		start := len(log) - jobLogTailBytes
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(log)-1, len(log)))
		w.Header().Set("Content-Length", fmt.Sprint(jobLogTailBytes))
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, log[start:start+1000])
		// Ending the response early gives the scanner a partial tail and a read error.
	}))
	defer server.Close()
	got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
	// The head and partial tail meet exactly; the first remaining gap is at
	// the end of the last complete line received from the tail.
	want := int64(strings.LastIndexByte(log[:len(log)-jobLogTailBytes+1000], '\n') + 1)
	if err != nil || got.ResumeOffset != want || got.ScannedBytes != want {
		t.Fatalf("resume=%d bytes=%d want=%d err=%v", got.ResumeOffset, got.ScannedBytes, want, err)
	}
}

// jobLogPadding streams a long printable line without allocating its contents.
type jobLogPadding struct{}

func (jobLogPadding) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

func TestScanActionsJobLogKeepsFirstUnprocessedLineAtTheCap(t *testing.T) {
	const prefix = "complete line\n"
	log := io.MultiReader(strings.NewReader(prefix), io.LimitReader(jobLogPadding{}, jobLogStreamLimit))
	got, end, err := scanJobLog(log, 0, -1, false, false, false)
	if err != nil || !got.Truncated || got.TotalLines != 1 || end != int64(len(prefix)) || got.ScannedBytes != end {
		t.Fatalf("truncated=%v lines=%d end=%d bytes=%d err=%v", got.Truncated, got.TotalLines, end, got.ScannedBytes, err)
	}
}

func TestReadActionsJobLogInterruptedTailWithUnreadHead(t *testing.T) {
	log := jobLogFixture(90000, nil)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
			http.Error(w, "head unavailable", http.StatusServiceUnavailable)
			return
		}
		start := len(log) - jobLogTailBytes
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(log)-1, len(log)))
		w.Header().Set("Content-Length", fmt.Sprint(jobLogTailBytes))
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, log[start:start+1000])
	}))
	defer server.Close()
	got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
	if err != nil || got.ResumeOffset != 0 || len(got.Tail) == 0 || got.ScannedBytes <= 0 {
		t.Fatalf("resume=%d tail=%d bytes=%d err=%v", got.ResumeOffset, len(got.Tail), got.ScannedBytes, err)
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

func TestReadActionsJobLogPagesSkipPartialFirstLineWithOrWithoutRange(t *testing.T) {
	for _, ranged := range []bool{true, false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !ranged {
				r.Header.Del("Range")
			}
			http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader("alpha\nbeta\n"))
		}))
		for _, offset := range []int64{2, 6} {
			got, err := readJobLogPage(t.Context(), mustURL(t, server.URL), offset)
			if err != nil || len(got.Page) != 1 || got.Page[0].Text != "beta" || got.Page[0].Offset != 6 || got.NextOffset != -1 {
				t.Fatalf("ranged=%v offset=%d got=%+v err=%v", ranged, offset, got, err)
			}
		}
		server.Close()
	}
}

func TestReadActionsJobLogResumeSkipsOnlyLeadingFragment(t *testing.T) {
	const prefix = "first Error: failed\n"
	const last = "last line"
	const log = prefix + last
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
	}))
	defer server.Close()
	for _, tc := range []struct {
		from, wantLines, wantFailures, wantFirst int64
	}{
		{0, 2, 1, 0},
		{1, 1, 0, int64(len(prefix))},
		{int64(len(prefix)), 1, 0, int64(len(prefix))},
		{int64(len(log)), 0, 0, int64(len(log))},
	} {
		got, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), tc.from)
		if err != nil || got.TotalLines != tc.wantLines || got.Failures != tc.wantFailures ||
			got.ScannedBytes != int64(len(log))-tc.wantFirst || got.ResumeOffset != -1 || got.TotalBytes != int64(len(log)) ||
			int64(len(got.Tail)) != tc.wantLines || len(got.Tail) > 0 && got.Tail[0].Offset != tc.wantFirst {
			t.Fatalf("scan_from=%d got=%+v err=%v", tc.from, got, err)
		}
	}
}

func TestReadActionsJobLogUnknownLengthInterruptedPageKeepsContinuation(t *testing.T) {
	// Interrupt an ordinary chunked read after some successful output. The
	// server supplied no Content-Length, so the client knows only the prefix.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "complete line\npartial")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	got, err := readJobLogPage(t.Context(), mustURL(t, server.URL), 0)
	if err != nil || got.TotalBytes != -1 || len(got.Page) != 1 || got.Page[0].Text != "complete line" || got.NextOffset != int64(len("complete line\n")) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestReadActionsJobLogRejectsResumeWithNoProgress(t *testing.T) {
	t.Run("ignored range beyond absolute budget", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, "head\nresume here\n")
		}))
		defer server.Close()
		if _, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), jobLogStreamLimit+1); err == nil ||
			!strings.Contains(err.Error(), "bounded unranged excerpt read") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("line exceeds stream budget", func(t *testing.T) {
		const start int64 = 5
		const readStart = start - 1
		const total = start + jobLogStreamLimit + 2
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", readStart, total-1, total))
			w.Header().Set("Content-Length", fmt.Sprint(total-readStart))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.CopyN(w, jobLogPadding{}, total-readStart)
		}))
		defer server.Close()
		if _, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), start); err == nil ||
			!strings.Contains(err.Error(), "bounded excerpt read") {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestScanActionsJobLogProviderPageStopsAtKnownContinuation(t *testing.T) {
	const rows = 4000
	line := strings.Repeat("x", JobLogLineBytes) + "\n"
	log := strings.Repeat(line, rows)
	source := strings.NewReader(log)
	out, end, err := scanJobLog(source, 0, 0, false, false, true)
	if err != nil || out.NextOffset <= 0 || out.NextOffset != end || out.TotalLines >= rows || source.Len() < len(log)-2*(64<<10) {
		t.Fatalf("next=%d end=%d lines=%d read=%d err=%v", out.NextOffset, end, out.TotalLines, len(log)-source.Len(), err)
	}
	full, err := ScanActionsJobLog(strings.NewReader(log), 0)
	if err != nil || full.TotalLines != rows || full.TotalBytes != int64(len(log)) || full.NextOffset != out.NextOffset {
		t.Fatalf("full bytes=%d lines=%d next=%d err=%v", full.TotalBytes, full.TotalLines, full.NextOffset, err)
	}
}

func TestReadActionsJobLogFinalLineRequiresFullReportedRange(t *testing.T) {
	for _, tc := range []struct {
		name, delivered, want string
		next                  int64
	}{
		{"short final range", "first\npar", "first", 6},
		{"complete final range without newline", "first\nfinal", "final", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Range", "bytes 0-10/11")
				w.WriteHeader(http.StatusPartialContent)
				w.(http.Flusher).Flush()
				fmt.Fprint(w, tc.delivered)
			}))
			defer server.Close()
			got, err := readJobLogPage(t.Context(), mustURL(t, server.URL), 0)
			if err != nil || len(got.Page) == 0 || got.Page[len(got.Page)-1].Text != tc.want || got.NextOffset != tc.next {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}

func TestReadActionsJobLogRefusesStaleRepositoryName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repositories/20" {
			t.Errorf("log lookup attempted despite stale retained selector: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"id":20,"full_name":"owner/renamed","default_branch":"main"}`)
	}))
	defer server.Close()
	if _, err := testGitHub(server, "synthetic-secret").ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1); err == nil {
		t.Fatal("accepted a selector that no longer names the retained numeric repository")
	}
}

func TestReadActionsJobLogJoinsActualFinalLinesWhenSuffixStartsMidLine(t *testing.T) {
	for _, suffix := range []string{"", "one actual suffix line\n"} {
		log := jobLogFixture(100, nil) + strings.Repeat("x", jobLogTailBytes+40) + "\n" + suffix
		want, err := ScanActionsJobLog(strings.NewReader(log), -1)
		if err != nil {
			t.Fatal(err)
		}
		g, stop := logStorage(t, log, false)
		got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
		stop()
		if err != nil || got.ResumeOffset != -1 || len(got.Tail) != JobLogTailLines || !slices.Equal(got.Tail, want.Tail) {
			t.Fatalf("tail length=%d resume=%d err=%v", len(got.Tail), got.ResumeOffset, err)
		}
	}
}

func TestReadActionsJobLogDoesNotFillTailAcrossGap(t *testing.T) {
	const suffix = "one actual suffix line\n"
	log := "complete head line\n" + strings.Repeat("x", jobLogTailBytes+40) + "\n" + suffix
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "\"fixture-log\"")
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			const head = "complete head line\n"
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(head)-1, len(log)))
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, head)
			return
		}
		http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
	}))
	defer server.Close()
	got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
	if err != nil || got.ResumeOffset != int64(len("complete head line\n")) || len(got.Tail) != 1 || got.Tail[0].Text != strings.TrimSuffix(suffix, "\n") {
		t.Fatalf("tail=%+v resume=%d err=%v", got.Tail, got.ResumeOffset, err)
	}
}

func TestJobLogTextBoundsRepairedUTF8(t *testing.T) {
	data := []byte(strings.Repeat("\xffa", JobLogLineBytes/2))
	got := jobLogText(data, true)
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "…") || len(got) > JobLogLineBytes+len("…") {
		t.Fatalf("valid=%v suffix=%v bytes=%d", utf8.ValidString(got), strings.HasSuffix(got, "…"), len(got))
	}
	plain := strings.Repeat("a", JobLogLineBytes)
	if got := jobLogText([]byte(plain), true); got != plain {
		t.Fatalf("exactly sized ASCII was shortened: %d", len(got))
	}
}

func TestScanActionsJobLogMarksCappedPreviewBeforeCarriageReturns(t *testing.T) {
	log := "first\r\n" + "a" + strings.Repeat("\r", 799) + "b\n"
	for _, offset := range []int64{-1, 0} {
		got, err := ScanActionsJobLog(strings.NewReader(log), offset)
		if err != nil {
			t.Fatal(err)
		}
		lines := got.Tail
		if offset >= 0 {
			lines = got.Page
		}
		if len(lines) != 2 || lines[0].Text != "first" ||
			!strings.HasSuffix(lines[1].Text, "…") || lines[1].Offset != int64(len("first\r\n")) ||
			len(lines[1].Text) > JobLogLineBytes+len("…") {
			t.Fatalf("offset=%d lines=%+v", offset, lines)
		}
	}
}

func TestReadActionsJobLogRetainsCompleteFirstSuffixLine(t *testing.T) {
	failure := "##[error] first line of suffix\n"
	fromBoundary := failure + strings.Repeat("x", jobLogTailBytes-len(failure)-1) + "\n"
	for _, boundary := range []bool{true, false} {
		t.Run(fmt.Sprintf("boundary=%t", boundary), func(t *testing.T) {
			head := "first head line\n"
			if !boundary {
				head += "z"
			}
			log := head + fromBoundary
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
					http.Error(w, "head unavailable", http.StatusServiceUnavailable)
					return
				}
				http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
			}))
			defer server.Close()
			got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
			if err != nil || got.ResumeOffset != 0 || got.TotalBytes != int64(len(log)) {
				t.Fatalf("result=%+v err=%v", got, err)
			}
			if boundary {
				if got.Failures != 1 || len(got.Tail) < 1 || got.Tail[0].Offset != int64(len(head)) ||
					got.Tail[0].Text != strings.TrimSuffix(failure, "\n") {
					t.Fatalf("complete first suffix line was lost: %+v", got)
				}
			} else if got.Failures != 0 || len(got.Tail) != 1 ||
				got.Tail[0].Offset != int64(len(head)+len(failure)) {
				t.Fatalf("leading suffix fragment was treated as a line: %+v", got)
			}
		})
	}
}

func TestReadActionsJobLogSuffixDeadlineAcceptsOnlyConfirmedEmptyHead(t *testing.T) {
	old := jobLogTailLimit
	jobLogTailLimit = 60 * time.Millisecond
	t.Cleanup(func() { jobLogTailLimit = old })
	for _, tc := range []struct {
		name           string
		status         int
		confirmed      bool
		explicitLength bool
		unframed       bool
	}{
		{"unsatisfied range", http.StatusRequestedRangeNotSatisfiable, true, false, false},
		{"explicit zero content length", http.StatusOK, true, true, false},
		{"clean chunked EOF", http.StatusOK, true, false, false},
		{"unframed without corroboration", http.StatusOK, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
					<-r.Context().Done()
					return
				}
				if tc.status == http.StatusRequestedRangeNotSatisfiable {
					w.Header().Set("Content-Range", "bytes */0")
					w.WriteHeader(tc.status)
					fmt.Fprint(w, "Error: this is not a log line\n")
					return
				}
				if tc.unframed {
					conn, wire, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer conn.Close()
					fmt.Fprint(wire, "HTTP/1.0 200 OK\r\nConnection: close\r\n\r\n")
					wire.Flush()
					return
				}
				if tc.explicitLength {
					w.Header().Set("Content-Length", "0")
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush() // No advertised length unless above.
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			got, err := readJobLogExcerpt(ctx, mustURL(t, server.URL))
			cancel()
			server.Close()
			if tc.confirmed {
				if err != nil || got.TotalLines != 0 || got.TotalBytes != 0 || got.ResumeOffset != -1 {
					t.Fatalf("confirmed empty result=%+v err=%v", got, err)
				}
			} else if err == nil {
				t.Fatalf("accepted unconfirmed zero-length stream: %+v", got)
			}
		})
	}
}

func TestReadActionsJobLogRejectsContradictory416ButAcceptsPastEnd(t *testing.T) {
	for _, total := range []int{0, 12} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		}))
		location := mustURL(t, server.URL)
		_, pageErr := readJobLogPage(t.Context(), location, 0)
		_, excerptErr := readJobLogExcerpt(t.Context(), location)
		_, resumeErr := readJobLogExcerptFrom(t.Context(), location, 1)
		if (pageErr != nil) != (total != 0) || (excerptErr != nil) != (total != 0) || (resumeErr != nil) != (total != 0) {
			t.Errorf("total=%d page=%v excerpt=%v resume=%v", total, pageErr, excerptErr, resumeErr)
		}
		page, err := readJobLogPage(t.Context(), location, 20)
		if err != nil || page.TotalBytes != int64(total) || page.NextOffset != -1 {
			t.Errorf("past-end total=%d page=%+v err=%v", total, page, err)
		}
		server.Close()
	}
}

func TestReadActionsJobLogSuffixDeadlineStillAllowsBoundedHead(t *testing.T) {
	old := jobLogTailLimit
	jobLogTailLimit = 60 * time.Millisecond
	t.Cleanup(func() { jobLogTailLimit = old })
	const head = "available head line\n"
	log := head + strings.Repeat("x", jobLogTailBytes)
	for _, readable := range []bool{true, false} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", len(head), len(log)-1, len(log)))
				w.WriteHeader(http.StatusPartialContent)
				fmt.Fprint(w, "partial suffix")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			if !readable {
				http.Error(w, "head unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(head)-1, len(log)))
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, head)
		}))
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		got, err := readJobLogExcerpt(ctx, mustURL(t, server.URL))
		cancel()
		server.Close()
		if readable {
			if err != nil || got.ResumeOffset != int64(len(head)) || len(got.Tail) != 1 || got.Tail[0].Text != strings.TrimSuffix(head, "\n") {
				t.Fatalf("head fallback got=%+v err=%v", got, err)
			}
		} else if err == nil {
			t.Fatal("two failed reads returned success")
		}
	}
}

func TestReadActionsJobLogRejectsPartialIntervalsOutsideRequestedWindow(t *testing.T) {
	for _, suffix := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", 4<<20-1, 4<<20))
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, "not the requested interval\n")
		}))
		location := mustURL(t, server.URL)
		var err error
		if suffix {
			_, err = readJobLogExcerpt(t.Context(), location)
		} else {
			_, err = readJobLogPage(t.Context(), location, 0)
		}
		server.Close()
		if err == nil {
			t.Errorf("accepted out-of-bounds partial interval (suffix=%v)", suffix)
		}
	}
}

func TestReadActionsJobLogProbesChunkedFullResponseForExplicitTail(t *testing.T) {
	const finalFailure = "##[error] final failure"
	log := strings.Repeat("ordinary log line\n", jobLogTailBytes/10) + finalFailure + "\n"
	for _, ranged := range []bool{true, false} {
		t.Run(fmt.Sprintf("absolute-range=%t", ranged), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", "\"fixture-log\"")
				requestedRange := r.Header.Get("Range")
				if strings.HasPrefix(requestedRange, "bytes=-") {
					// Flush before writing to force an unknown response length.
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					if ranged {
						// This slow full stream cannot yield the failure in
						// time. The exact absolute tail request can.
						<-r.Context().Done()
						return
					}
					fmt.Fprint(w, "ordinary fallback line\n")
					return
				}
				if !ranged {
					if requestedRange != "bytes=0-0" {
						t.Errorf("unexpected fallback range %q", requestedRange)
					}
					fmt.Fprint(w, "Error: must not scan the ignored probe\n")
					return
				}
				http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(log))
			}))
			defer server.Close()
			got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
			if err != nil {
				t.Fatal(err)
			}
			if !ranged {
				if got.Failures != 0 || len(got.Tail) != 1 || got.Tail[0].Text != "ordinary fallback line" {
					t.Fatalf("fallback scanned the wrong response: %+v", got)
				}
				return
			}
			if got.Failures != 1 || got.TotalBytes != int64(len(log)) || got.ResumeOffset != -1 ||
				len(got.Tail) == 0 || got.Tail[len(got.Tail)-1].Text != finalFailure {
				t.Fatalf("explicit tail missing final error: %+v", got)
			}
		})
	}
}

func TestReadActionsJobLogNeverScansExplicitSuffix416ErrorBody(t *testing.T) {
	for _, total := range []int{0, 1 << 20} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
				w.Header().Set("Content-Length", fmt.Sprint(5<<20))
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			fmt.Fprint(w, "Error: storage status\nNot a job log\n")
		}))
		got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
		server.Close()
		if (err != nil) != (total != 0) || got.TotalLines != 0 || len(got.Tail) != 0 || got.ScannedBytes != 0 {
			t.Errorf("total=%d log=%+v err=%v", total, got, err)
		}
	}
}

func TestReadActionsJobLogRejectsInitialScanWithNoWholeLineAtCap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(jobLogStreamLimit+8))
		w.WriteHeader(http.StatusOK) // storage does not support ranges
		w.(http.Flusher).Flush()
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
			return // Only the length is needed before the explicit tail request.
		}
		_, _ = io.CopyN(w, jobLogPadding{}, jobLogStreamLimit+8)
	}))
	defer server.Close()
	if _, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL)); err == nil ||
		!strings.Contains(err.Error(), "bounded excerpt read") {
		t.Fatalf("err=%v", err)
	}
}

func TestReadActionsJobLogKeepsUnterminatedLongFinalLineAtVerifiedEOF(t *testing.T) {
	log := jobLogFixture(50, nil) + "##[error] final failure " + strings.Repeat("x", jobLogTailBytes+100)
	want, err := ScanActionsJobLog(strings.NewReader(log), -1)
	if err != nil {
		t.Fatal(err)
	}
	g, stop := logStorage(t, log, false)
	defer stop()
	got, err := g.ReadActionsJobLog(t.Context(), "owner/repo", 20, 77, -1, -1)
	if err != nil || got.ResumeOffset != -1 || got.ScannedBytes != int64(len(log)) ||
		got.Failures != 1 || !slices.Equal(got.Tail, want.Tail) {
		t.Fatalf("resume=%d scanned=%d failures=%d tail=%d err=%v", got.ResumeOffset, got.ScannedBytes, got.Failures, len(got.Tail), err)
	}
}

func TestReadActionsJobLogDoesNotAdvertiseAnUnrangedCursorBeyondStreamCap(t *testing.T) {
	const prefix = "first complete line\n"
	const count = jobLogStreamLimit + 64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(count))
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
			return // The first request only supplies the total size.
		}
		_, _ = fmt.Fprint(w, prefix)
		_, _ = io.CopyN(w, jobLogPadding{}, count-int64(len(prefix)))
	}))
	defer server.Close()
	location := mustURL(t, server.URL)
	for _, read := range []struct {
		name string
		run  func() (ActionsJobLog, error)
	}{
		{"initial excerpt", func() (ActionsJobLog, error) { return readJobLogExcerpt(t.Context(), location) }},
		{"head fallback", func() (ActionsJobLog, error) { return readJobLogExcerptFrom(t.Context(), location, 0) }},
		{"page", func() (ActionsJobLog, error) { return readJobLogPage(t.Context(), location, 0) }},
	} {
		t.Run(read.name, func(t *testing.T) {
			got, err := read.run()
			if err != nil || !got.Truncated || got.TotalLines != 1 || got.ScannedBytes != int64(len(prefix)) ||
				got.ResumeOffset != -1 || got.NextOffset != -1 {
				t.Fatalf("partial result incorrectly continued: %+v err=%v", got, err)
			}
		})
	}
}

func TestReadActionsJobLogUnknownLengthVerifiedEOFEstablishesSize(t *testing.T) {
	const log = "first line\nlast line"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		fmt.Fprint(w, log)
	}))
	defer server.Close()
	for _, read := range []func(context.Context, *url.URL) (ActionsJobLog, error){
		func(ctx context.Context, location *url.URL) (ActionsJobLog, error) {
			return readJobLogPage(ctx, location, 0)
		},
		readJobLogExcerpt,
		func(ctx context.Context, location *url.URL) (ActionsJobLog, error) {
			return readJobLogExcerptFrom(ctx, location, 0)
		},
	} {
		got, err := read(t.Context(), mustURL(t, server.URL))
		if err != nil || got.TotalBytes != int64(len(log)) || got.ScannedBytes != int64(len(log)) || got.TotalLines != 2 {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	}
}

func TestReadActionsJobLogInterruptedRangeIgnoredResumeRetainsSizeEvidence(t *testing.T) {
	const prefix = "first line\nsecond line\n"
	for _, tc := range []struct {
		name      string
		wantTotal int64
	}{
		{"advertised", 1000},
		{"unknown", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.wantTotal >= 0 {
					w.Header().Set("Content-Length", fmt.Sprint(tc.wantTotal))
				}
				fmt.Fprint(w, prefix+"partial")
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}))
			defer server.Close()
			got, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), 0)
			if err != nil || got.TotalBytes != tc.wantTotal || got.TotalLines != 2 ||
				got.ResumeOffset != int64(len(prefix)) || got.ScannedBytes != int64(len(prefix)) {
				t.Fatalf("got=%+v err=%v", got, err)
			}
		})
	}
}

func TestReadActionsJobLogResumesInterruptedRangeIgnoringExcerpt(t *testing.T) {
	const prefix = "complete line\n"
	const suffix = "next line\nfinal line\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
			w.Header().Set("Content-Length", fmt.Sprint(len(prefix)+len(suffix)))
			fmt.Fprint(w, prefix+"partial")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		fmt.Fprint(w, prefix+suffix) // All reads deliberately ignore Range.
	}))
	defer server.Close()
	location := mustURL(t, server.URL)
	first, err := readJobLogExcerpt(t.Context(), location)
	if err != nil || first.TotalLines != 1 || first.ResumeOffset != int64(len(prefix)) {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	for _, offset := range []int64{1, first.ResumeOffset} {
		got, err := readJobLogExcerptFrom(t.Context(), location, offset)
		if err != nil || got.TotalLines != 2 || got.ScannedBytes != int64(len(suffix)) || got.TotalBytes != int64(len(prefix)+len(suffix)) ||
			got.ResumeOffset != -1 || len(got.Tail) != 2 || got.Tail[0].Offset != int64(len(prefix)) || got.Tail[0].Text != "next line" {
			t.Fatalf("offset=%d resumed=%+v err=%v", offset, got, err)
		}
	}
}

func TestReadActionsJobLogResumeAtUnrangedBoundaryEOF(t *testing.T) {
	const log = "one\n"
	for _, advertised := range []bool{true, false} {
		t.Run(fmt.Sprintf("length-advertised=%t", advertised), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if advertised {
					w.Header().Set("Content-Length", fmt.Sprint(len(log)))
				} else {
					w.(http.Flusher).Flush()
				}
				fmt.Fprint(w, log)
			}))
			defer server.Close()
			for _, from := range []int64{int64(len(log)), int64(len(log) + 1), int64(len(log) + 2)} {
				got, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), from)
				if err != nil || got.TotalBytes != int64(len(log)) || got.TotalLines != 0 ||
					got.ScannedBytes != 0 || got.ResumeOffset != -1 || len(got.Tail) != 0 {
					t.Fatalf("from=%d got=%+v err=%v", from, got, err)
				}
			}
		})
	}
	t.Run("incomplete partial response is not EOF", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Range", "bytes 4-5/6")
			w.WriteHeader(http.StatusPartialContent)
		}))
		defer server.Close()
		if _, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), 5); err == nil {
			t.Fatal("accepted partial response without its boundary byte")
		}
	})
}

func TestReadActionsJobLogLookbehindDoesNotConsumePagePayload(t *testing.T) {
	const offset = int64(4)
	log := "one\n" + strings.Repeat("x", jobLogPageRead-1) + "\n" + "tail\n"
	wantRange := fmt.Sprintf("bytes=%d-%d", offset-1, offset+jobLogPageRead-1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Range"); got != wantRange {
			t.Errorf("range = %q, want %q", got, wantRange)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		last := offset + jobLogPageRead - 1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset-1, last, len(log)))
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, log[offset-1:last+1])
	}))
	defer server.Close()

	got, err := readJobLogPage(t.Context(), mustURL(t, server.URL), offset)
	if err != nil || len(got.Page) != 1 || got.Page[0].Offset != offset ||
		got.NextOffset != offset+jobLogPageRead {
		t.Fatalf("the exact payload-sized line must be retained: lines=%d next=%d err=%v",
			len(got.Page), got.NextOffset, err)
	}
}

func TestReadActionsJobLogShortValidRangeDoesNotSkipFirstLine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-4/13")
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, "first")
	}))
	defer server.Close()
	if got, err := readJobLogPage(t.Context(), mustURL(t, server.URL), 0); err == nil {
		t.Fatalf("short storage range advanced past a fitting line: %+v", got)
	}
}

func TestReadActionsJobLogTailProbeSizeSurvivesInterruptedUnknownLength(t *testing.T) {
	for _, tc := range []struct {
		name       string
		body       string
		tag        string
		total      int64
		emptyProbe bool
	}{
		{"bound partial", "one\npa", "\"fixture-log\"", 8, false},
		{"empty bound probe", "one\npa", "\"fixture-log\"", -1, true},
		{"probe contradicted by partial line", "one\nabcde", "\"fixture-log\"", -1, false},
		{"unbound partial", "one\npa", "", -1, false},
		{"different representation", "one\npa", "\"fixture-other\"", -1, false},
		{"weak validator", "one\npa", "W/\"fixture-log\"", -1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == "bytes=0-0" {
					w.Header().Set("ETag", "\"fixture-log\"")
					if tc.emptyProbe {
						w.Header().Set("Content-Range", "bytes 0-0/8")
						w.Header().Set("Content-Length", "1")
						w.WriteHeader(http.StatusPartialContent)
						return
					}
					http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader("one\ntwo\n"))
					return
				}
				if tc.tag != "" {
					w.Header().Set("ETag", tc.tag)
				}
				fmt.Fprint(w, tc.body)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}))
			defer server.Close()
			got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
			if err != nil || got.TotalBytes != tc.total || got.TotalLines != 1 || got.ResumeOffset != 4 {
				t.Fatalf("lost validated probe size or whole-line progress: %+v, %v", got, err)
			}
		})
	}
}

func TestReadActionsJobLogCloseDelimitedResumeDoesNotInventEOF(t *testing.T) {
	for _, from := range []int64{4, 9, 10} {
		t.Run(strconv.FormatInt(from, 10), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				conn, wire, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				fmt.Fprint(wire, "HTTP/1.0 200 OK\r\nConnection: close\r\n\r\none\ntwo\n")
				wire.Flush()
			}))
			defer server.Close()
			got, err := readJobLogExcerptFrom(t.Context(), mustURL(t, server.URL), from)
			if from == 4 {
				if err != nil || got.TotalBytes != -1 || got.ResumeOffset != 8 || len(got.Tail) != 1 || got.Tail[0].Text != "two" {
					t.Fatalf("unframed prefix lost progress or invented an exact EOF: %+v, %v", got, err)
				}
			} else if err == nil {
				t.Fatalf("unframed prefix/boundary close invented an exact EOF: %+v", got)
			}
		})
	}
}

func TestReadActionsJobLogInitialUnframedCloseCannotProveEOF(t *testing.T) {
	for _, probe := range []string{"", "one\n", "one\npar", "one\npartial\n"} {
		t.Run(strconv.Itoa(len(probe)), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if probe != "" && r.Header.Get("Range") == "bytes=0-0" {
					http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(probe))
					return
				}
				conn, wire, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				fmt.Fprint(wire, "HTTP/1.0 200 OK\r\nConnection: close\r\n\r\none\npar")
				wire.Flush()
			}))
			defer server.Close()
			location := mustURL(t, server.URL)
			page, err := readJobLogPage(t.Context(), location, 0)
			if err != nil || page.TotalBytes != -1 || page.NextOffset != 4 || len(page.Page) != 1 || page.Page[0].Text != "one" {
				t.Fatalf("partial page coverage: %+v, %v", page, err)
			}
			resumed, err := readJobLogExcerptFrom(t.Context(), location, 0)
			if err != nil || resumed.TotalBytes != -1 || resumed.ResumeOffset != 4 ||
				len(resumed.Tail) != 1 || resumed.Tail[0].Text != "one" {
				t.Fatalf("partial resumed coverage: %+v, %v", resumed, err)
			}
			excerpt, err := readJobLogExcerpt(t.Context(), location)
			if err != nil || excerpt.TotalBytes != -1 || excerpt.ResumeOffset != 4 ||
				len(excerpt.Tail) != 1 || excerpt.Tail[0].Text != "one" {
				t.Fatalf("excerpt promoted an unframed fragment: %+v, %v", excerpt, err)
			}
		})
	}
}

func TestReadActionsJobLogFramedEmptyDoesNotNeedSizeProbe(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			t.Error("independently framed empty response should not need a size probe")
		}
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
	if err != nil || got.TotalBytes != 0 || got.TotalLines != 0 || got.ResumeOffset != -1 {
		t.Fatalf("framed response did not confirm an empty log: %+v, %v", got, err)
	}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	fallback, err := readJobLogHeadAfterTailTimeout(t.Context(), expired, mustURL(t, server.URL), context.DeadlineExceeded)
	if err != nil || fallback.TotalBytes != 0 || !fallback.confirmedEmpty || fallback.ResumeOffset != -1 {
		t.Fatalf("head fallback did not accept a proven empty log: %+v, %v", fallback, err)
	}
}

func TestJobLogPageScanSeparatesIgnoredRangePrefixFromCoverage(t *testing.T) {
	for _, tc := range []struct {
		body                           string
		base, raw, skipped, totalLines int64
	}{
		{"one\ntwo\nthree\n", 0, 14, 4, 3},
		{"two\nthree\n", 4, 10, 0, 2},
	} {
		out, end, err := scanJobLog(strings.NewReader(tc.body), tc.base, 4, false, false, true)
		if err != nil || end != 14 || out.ScannedBytes != tc.raw ||
			out.PageSkippedBytes != tc.skipped || out.TotalLines != tc.totalLines ||
			len(out.Page) != 2 || out.Page[0].Offset != 4 || out.Page[1].Offset != 8 {
			t.Fatalf("page prefix accounting: %+v, end=%d, err=%v", out, end, err)
		}
	}
}

func TestIncompleteUnrangedJobLogCapOmitsUnusableCursors(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		unranged, incomplete bool
		end, cursor          int64
		wantTruncated        bool
		wantCursor           int64
	}{
		{"incomplete prefix at cap", true, true, jobLogStreamLimit, jobLogStreamLimit, true, -1},
		{"earlier whole-line continuation", true, true, jobLogStreamLimit, jobLogStreamLimit - 8, true, jobLogStreamLimit - 8},
		{"within cap", true, true, jobLogStreamLimit - 1, jobLogStreamLimit - 1, false, jobLogStreamLimit - 1},
		{"verified EOF at cap", true, false, jobLogStreamLimit, -1, false, -1},
		{"validated range may continue", false, true, jobLogStreamLimit, jobLogStreamLimit, false, jobLogStreamLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := ActionsJobLog{NextOffset: tc.cursor, ResumeOffset: tc.cursor, consumedThrough: tc.end}
			markUnresumableJobLogCap(&out, tc.unranged, tc.incomplete, tc.end, -1, jobLogStreamLimit)
			if out.Truncated != tc.wantTruncated || out.NextOffset != tc.wantCursor || out.ResumeOffset != tc.wantCursor {
				t.Fatalf("wrong cap result: %+v", out)
			}
		})
	}
}

func TestActionsLogChangedRangeSizeDoesNotConfirmCoverage(t *testing.T) {
	log := jobLogFixture(90000, nil)
	for _, mode := range []string{"matching", "changed partial", "changed full", "unknown full", "no validator"} {
		changed := mode == "changed partial" || mode == "changed full"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A strong validator is required to reach the head/suffix comparison.
			// Even with matching validators, contradictory sizes forbid joining.
			if mode != "no validator" {
				w.Header().Set("ETag", `"ordinary-log"`)
			}
			body := log
			if changed && !strings.HasPrefix(r.Header.Get("Range"), "bytes=-") {
				body += "later ordinary line\n"
			}
			if !strings.HasPrefix(r.Header.Get("Range"), "bytes=-") && (mode == "changed full" || mode == "unknown full") {
				if mode == "changed full" {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				} else {
					w.(http.Flusher).Flush()
				}
				fmt.Fprint(w, body)
				return
			}
			http.ServeContent(w, r, "job.log", time.Time{}, strings.NewReader(body))
		}))
		got, err := readJobLogExcerpt(t.Context(), mustURL(t, server.URL))
		server.Close()
		wantResume := int64(-1)
		if mode == "no validator" {
			wantResume = 0
		}
		if err != nil || changed && (!got.Truncated || got.TotalBytes != -1 || got.ResumeOffset != 0) ||
			!changed && (got.Truncated != (mode == "no validator") || got.TotalBytes != int64(len(log)) || got.ResumeOffset != wantResume) {
			t.Fatalf("mode=%s: total=%d resume=%d truncated=%v err=%v", mode, got.TotalBytes, got.ResumeOffset, got.Truncated, err)
		}
	}
}

func TestActionsLogTailTimeoutAcceptsEmptyFramedHead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush() // clean empty chunked body, no Content-Length
	}))
	defer server.Close()
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	got, err := readJobLogHeadAfterTailTimeout(t.Context(), expired, mustURL(t, server.URL), context.DeadlineExceeded)
	if err != nil || !got.confirmedEmpty || got.TotalBytes != 0 || got.ResumeOffset != -1 {
		t.Fatalf("empty framed fallback: %+v, %v", got, err)
	}
}

func TestReadActionsJobLogEmptyPartialProbeDoesNotProveFinalLine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "bytes=0-0" {
			w.Header().Set("Content-Range", "bytes 0-0/7")
			w.Header().Set("Content-Length", "1")
			w.WriteHeader(http.StatusPartialContent)
			return
		}
		conn, wire, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprint(wire, "HTTP/1.0 200 OK\r\nConnection: close\r\n\r\none\npar")
		wire.Flush()
	}))
	defer server.Close()
	location := mustURL(t, server.URL)
	page, err := readJobLogPage(t.Context(), location, 0)
	if err != nil || page.TotalBytes != -1 || page.NextOffset != 4 || len(page.Page) != 1 {
		t.Fatalf("incomplete probe supplied page coverage: %+v, %v", page, err)
	}
	for _, read := range []func() (ActionsJobLog, error){
		func() (ActionsJobLog, error) { return readJobLogExcerpt(t.Context(), location) },
		func() (ActionsJobLog, error) { return readJobLogExcerptFrom(t.Context(), location, 0) },
	} {
		out, err := read()
		if err != nil || out.TotalBytes != -1 || out.ResumeOffset != 4 || len(out.Tail) != 1 {
			t.Fatalf("incomplete probe supplied excerpt coverage: %+v, %v", out, err)
		}
	}
}

func TestReadActionsJobLogResumeAtFramedStreamCap(t *testing.T) {
	const log = "one\ntwo\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(log)))
		fmt.Fprint(w, log)
	}))
	defer server.Close()
	at := int64(len(log))
	out, err := readJobLogExcerptFromWithLimit(t.Context(), mustURL(t, server.URL), at, at)
	if err != nil || out.TotalBytes != at || out.TotalLines != 0 || out.Truncated || out.ResumeOffset != -1 {
		t.Fatalf("current framed log should be complete exactly at cap: %+v, err=%v", out, err)
	}
}

func TestReadActionsJobLogConfiguredCapDistinguishesVerifiedEOF(t *testing.T) {
	for _, framed := range []bool{false, true} {
		t.Run(fmt.Sprint(framed), func(t *testing.T) {
			const log = "one\n"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if framed {
					w.Header().Set("Content-Length", fmt.Sprint(len(log)))
				} else {
					w.Header().Set("Transfer-Encoding", "identity")
					w.Header().Set("Connection", "close")
					w.(http.Flusher).Flush()
				}
				fmt.Fprint(w, log)
			}))
			defer server.Close()
			got, err := readJobLogExcerptFromWithLimit(t.Context(), mustURL(t, server.URL), 0, int64(len(log)))
			if err != nil || got.Truncated == framed || got.ResumeOffset != -1 ||
				len(got.Tail) != 1 || got.Tail[0].Text != "one" {
				t.Fatalf("framed=%t result=%+v err=%v", framed, got, err)
			}
		})
	}
}

type jobLogFixtureReader func([]byte) (int, error)

func (f jobLogFixtureReader) Read(p []byte) (int, error) { return f(p) }

func TestJobLogRangeProbeRequiresFramedEOF(t *testing.T) {
	for _, tc := range []struct {
		name      string
		framed    bool
		endAtByte error
		afterByte error
		extra     bool
		want      bool
		wantReads int
	}{
		{name: "framed separate EOF", framed: true, afterByte: io.EOF, want: true, wantReads: 2},
		{name: "framed EOF with final byte", framed: true, endAtByte: io.EOF, want: true, wantReads: 1},
		{name: "unframed EOF", afterByte: io.EOF, wantReads: 2},
		{name: "framing deadline", framed: true, afterByte: context.DeadlineExceeded, wantReads: 2},
		{name: "reader error with final byte", framed: true, endAtByte: io.ErrUnexpectedEOF, wantReads: 1},
		{name: "out of range byte is not emitted", framed: true, afterByte: io.EOF, extra: true, wantReads: 2},
		{name: "framing makes no progress", framed: true, wantReads: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads int
			body := &jobLogRangeBody{remaining: 1, framed: tc.framed, body: io.NopCloser(jobLogFixtureReader(func(p []byte) (int, error) {
				reads++
				if len(p) != 1 || reads > 2 {
					t.Fatalf("unexpected read: call=%d size=%d", reads, len(p))
				}
				if reads == 1 {
					p[0] = 'x'
					return 1, tc.endAtByte
				}
				if tc.extra {
					p[0] = 'y'
					return 1, tc.afterByte
				}
				return 0, tc.afterByte
			}))}
			if got := readJobLogProbeByte(body); got != tc.want || reads != tc.wantReads {
				t.Fatalf("completion=%t reads=%d, want %t and %d", got, reads, tc.want, tc.wantReads)
			}
			if tc.extra {
				var p [1]byte
				if n, err := body.Read(p[:]); n != 0 || err != io.ErrUnexpectedEOF || p[0] != 0 {
					t.Fatalf("range exposed extra data: n=%d err=%v byte=%d", n, err, p[0])
				}
			}
		})
	}
}

func TestJobLogExcerptPastAdvertisedUnrangedEndDoesNotRead(t *testing.T) {
	for _, total := range []int64{0, 3} {
		for _, from := range []int64{total + 1, 100} {
			resp := &http.Response{StatusCode: http.StatusOK, ContentLength: total, Body: io.NopCloser(jobLogFixtureReader(func([]byte) (int, error) {
				t.Fatal("past-end resume attempted to read body")
				return 0, io.EOF
			}))}
			out, err := readJobLogExcerptResponse(t.Context(), resp, 0, total, total, from, 100)
			if err != nil || out.TotalBytes != total || out.NextOffset != -1 || out.ResumeOffset != -1 || out.ScannedBytes != 0 || out.confirmedEmpty != (total == 0) {
				t.Fatalf("total=%d from=%d out=%+v err=%v", total, from, out, err)
			}
		}
	}
}
