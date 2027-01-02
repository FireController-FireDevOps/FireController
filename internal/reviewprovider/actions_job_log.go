package reviewprovider

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Job logs are plain text that GitHub serves only whole, from a short-lived
// signed storage URL. The log is streamed once and never held in memory: the
// scan keeps a small window of recent lines and a bounded result.
const (
	JobLogLineBytes     = 400      // longer lines are cut, marked with "…"
	JobLogFirstExcerpts = 2        // earliest failure windows kept
	JobLogLastExcerpts  = 4        // latest failure windows kept
	JobLogWindowLines   = 80       // lines in one failure window
	JobLogContextBefore = 25       // lines kept before a failure line
	JobLogContextAfter  = 15       // lines kept after a failure line
	JobLogTailLines     = 40       // last lines always returned by an excerpt read
	JobLogPageBytes     = 32 << 10 // text in one paged read
	JobLogMaxMarks      = 50       // further failure-line offsets listed
	jobLogStreamLimit   = 128 << 20
	jobLogTailBytes     = 2 << 20   // payload bytes read from the end of the log
	jobLogPageRead      = 256 << 10 // bytes fetched for one page
)

var (
	jobLogReadLimit = 14 * time.Second // whole read, inside the 20 s diagnostic budget
	jobLogTailLimit = 6 * time.Second  // the end of the log is read first
)

// ErrJobLogLineExceedsPageWindow means the bounded page contains no whole line.
var ErrJobLogLineExceedsPageWindow = errors.New("job log line exceeds the page read window")

// ActionsJobLogLine is one log line and the byte offset where it starts.
type ActionsJobLogLine struct {
	Offset  int64
	Text    string
	Failure bool // a failure marker anywhere in the line, even past the shown text
}

// ActionsJobLog is a bounded, read-only view of one job log. An excerpt read
// returns windows around failure lines plus the tail (from a scan start, when
// resuming); a paged read returns whole lines from an offset with the next
// offset to continue.
type ActionsJobLog struct {
	JobID      int64
	TotalBytes int64
	// Preserve the scanner's complete-prefix byte count while separately
	// retaining independently framed storage size for the public projection.
	StorageTotalBytes *int64 `json:"-"`
	TotalBytesUnknown bool   `json:"-"`
	PageSkippedBytes  int64  `json:"-"`
	TotalLines        int64
	Truncated         bool // the stream stopped at the safety limit
	Failures          int64
	Excerpts          [][]ActionsJobLogLine
	MoreMarks         []int64 // first-failure offsets of windows left out between the earliest and latest
	Tail              []ActionsJobLogLine
	Page              []ActionsJobLogLine
	NextOffset        int64 // -1 when the page reached the end
	// An excerpt read scans the end of the log first, then as much of the start
	// as time allows. ResumeOffset is the first unscanned byte (-1 when every
	// byte was scanned); page from it to read the rest.
	ResumeOffset int64
	ScannedBytes int64
	scanFrom     int64 // start of the first whole line scanned
	streamBytes  int64 // bytes consumed from this response, including incomplete fragments
	pageStopped  bool  // an unranged page filled before the response ended
	boundary     jobLogBoundaryContext
}

// jobLogBoundaryContext keeps only already-scanned whole lines needed to
// complete one clipped excerpt on either side of an adjacent range boundary.
type jobLogBoundaryContext struct {
	leading      []ActionsJobLogLine
	before       []ActionsJobLogLine
	firstFailure int64
	pendingAfter int
}

var jobLogMarkers = [][]byte{[]byte("##[error]"), []byte("FAILURE:"), []byte("* What went wrong:"), []byte(" FAILED"), []byte("Error: "), []byte("error: ")}

const jobLogMarkerMax = 32 // longer than every marker

func jobLogFailure(line []byte) bool {
	for _, marker := range jobLogMarkers {
		if bytes.Contains(line, marker) {
			return true
		}
	}
	return false
}

func jobLogText(line []byte) string {
	// A longer line kept only in part does not hold its own ending.
	if len(line) <= JobLogLineBytes || line[len(line)-1] == '\n' {
		line = bytes.TrimRight(line, "\r\n")
	}
	if len(line) > JobLogLineBytes {
		cut := JobLogLineBytes
		for cut > 0 && line[cut]&0xC0 == 0x80 { // keep UTF-8 whole
			cut--
		}
		return strings.ToValidUTF8(string(line[:cut]), "�") + "…"
	}
	return strings.ToValidUTF8(string(line), "�")
}

// ScanActionsJobLog reads all of r once. Memory stays bounded by the context
// window, the excerpt and page limits, and one buffered line.
func ScanActionsJobLog(r io.Reader, offset int64) (ActionsJobLog, error) {
	out, _, err := scanJobLog(r, 0, offset, false, false)
	return out, err
}

// scanJobLog scans one byte range of a log that starts at base. skipFirst drops
// a leading partial line; cutLast drops a trailing line with no newline because
// the range ended inside it. It returns what it scanned even when the read
// fails, with end as the first byte not covered by a whole scanned line.
func scanJobLog(r io.Reader, base, offset int64, skipFirst, cutLast bool) (ActionsJobLog, int64, error) {
	return scanJobLogWithin(r, base, offset, skipFirst, cutLast, jobLogStreamLimit)
}

func scanJobLogWithin(r io.Reader, base, offset int64, skipFirst, cutLast bool, streamLimit int64) (ActionsJobLog, int64, error) {
	return scanJobLogWithinMode(r, base, offset, skipFirst, cutLast, streamLimit, false)
}

func scanJobLogWithinMode(r io.Reader, base, offset int64, skipFirst, cutLast bool, streamLimit int64, stopAtPage bool) (ActionsJobLog, int64, error) {
	out := ActionsJobLog{NextOffset: -1, ResumeOffset: -1, scanFrom: base}
	reader := bufio.NewReaderSize(io.LimitReader(r, streamLimit+1), 64<<10)
	var before []ActionsJobLogLine // ring of recent lines for excerpt context
	var tail []ActionsJobLogLine
	var current []ActionsJobLogLine // the open excerpt window
	after, pageBytes := 0, 0
	position := base
	var failure error
	var linePrefix [2 * JobLogLineBytes]byte
	for {
		// Page scans still count bytes and whole lines before the cursor
		// and after the page fills, but never use any of their text.
		keepPrefix := offset < 0 || position >= offset && out.NextOffset < 0
		line, size, failed, err := readJobLogLine(reader, linePrefix[:0], keepPrefix, offset < 0)
		out.streamBytes += size
		if out.streamBytes > streamLimit {
			// The limit reader permits one sentinel byte, not a complete line.
			out.Truncated = true
			break
		}
		whole := err == nil || err == io.EOF && !cutLast
		if size > 0 && skipFirst {
			skipFirst = false
			if whole {
				position += size
				size = 0
			}
		}
		if out.TotalLines == 0 {
			out.scanFrom = position
		}
		if size > 0 && whole {
			start := position
			position += size
			out.TotalLines++
			if offset >= 0 {
				if start >= offset && out.NextOffset < 0 {
					text := jobLogText(line)
					if pageBytes > 0 && pageBytes+len(text) > JobLogPageBytes {
						out.NextOffset = start
						if stopAtPage && err == nil {
							out.pageStopped = true
							break
						}
					} else {
						if len(out.Page) == 0 {
							out.PageSkippedBytes = start - out.scanFrom
						}
						out.Page = append(out.Page, ActionsJobLogLine{Offset: start, Text: text})
						pageBytes += len(text) + 1
					}
				}
			} else {
				entry := ActionsJobLogLine{Offset: start, Text: jobLogText(line), Failure: failed}
				if len(out.boundary.leading) < JobLogContextBefore {
					out.boundary.leading = append(out.boundary.leading, entry)
				}
				if failed {
					if out.Failures == 0 {
						out.boundary.firstFailure = start
					}
					out.Failures++
				}
				switch {
				case current != nil:
					current = append(current, entry)
					if failed {
						after = JobLogContextAfter
					} else {
						after--
					}
				case failed:
					current = append(append([]ActionsJobLogLine{}, before...), entry)
					after = JobLogContextAfter
				}
				if current != nil && (after == 0 || len(current) >= JobLogWindowLines) {
					out.keepExcerpt(current)
					current, before = nil, nil
				} else if current == nil {
					before = append(before, entry)
					if len(before) > JobLogContextBefore {
						before = before[1:]
					}
				}
				tail = append(tail, entry)
				if len(tail) > JobLogTailLines {
					tail = tail[1:]
				}
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			failure = err
			break
		}
	}
	if current != nil {
		out.boundary.pendingAfter = min(after, JobLogWindowLines-len(current))
		out.keepExcerpt(current)
	} else {
		out.boundary.before = before
	}
	out.TotalBytes, out.ScannedBytes = position, position-out.scanFrom
	if offset < 0 {
		out.Tail = tail
	}
	return out, position, failure
}

// keepExcerpt keeps the earliest windows and a ring of the latest; a window
// dropped from the middle leaves its first failure line's offset for paging.
func (out *ActionsJobLog) keepExcerpt(window []ActionsJobLogLine) {
	out.Excerpts = append(out.Excerpts, window)
	if len(out.Excerpts) <= JobLogFirstExcerpts+JobLogLastExcerpts {
		return
	}
	dropped := out.Excerpts[JobLogFirstExcerpts]
	if len(out.MoreMarks) < JobLogMaxMarks {
		out.MoreMarks = append(out.MoreMarks, FirstJobLogFailure(dropped))
	}
	out.Excerpts = append(out.Excerpts[:JobLogFirstExcerpts], out.Excerpts[JobLogFirstExcerpts+1:]...)
}

// readJobLogLine returns one line's kept prefix and its full length. The rest
// of an over-long line is discarded but still counted, so offsets stay exact.
// With detect it also finds a failure marker anywhere in the line, including
// one split between two buffered chunks.
func readJobLogLine(r *bufio.Reader, line []byte, keepPrefix, detect bool) ([]byte, int64, bool, error) {
	var size int64
	var seam []byte // the end of the previous chunk
	failed := false
	for {
		chunk, err := r.ReadSlice('\n')
		size += int64(len(chunk))
		if keep := cap(line) - len(line); keepPrefix && keep > 0 {
			line = append(line, chunk[:min(keep, len(chunk))]...)
		}
		if detect && !failed {
			failed = jobLogFailure(chunk) || len(seam) > 0 && jobLogFailure(append(seam, chunk[:min(len(chunk), jobLogMarkerMax)]...))
			if err == bufio.ErrBufferFull && !failed {
				seam = append(seam[:0], chunk[max(0, len(chunk)-jobLogMarkerMax):]...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return line, size, failed, err
	}
}

// ReadActionsJobLog reads one job log of the bound repository. GitHub answers
// the API read with a redirect to signed storage; those reads carry no
// credential and use byte ranges. An excerpt read scans the last 2 MiB first,
// then the start for the remaining time, so a slow or huge log still returns
// its final failures and a resume offset instead of nothing. No retry,
// mutation or other job's log is read.
func (g *GitHub) ReadActionsJobLog(ctx context.Context, repository string, repositoryID, jobID, offset, scanFrom int64) (ActionsJobLog, error) {
	if ctx == nil || !validRepositorySelector(repository) || repositoryID <= 0 || jobID <= 0 || offset < -1 || scanFrom < -1 || offset >= 0 && scanFrom >= 0 {
		return ActionsJobLog{}, invalidSelector()
	}
	if g == nil || g.httpClient == nil || !validBaseURL(g.baseURL) {
		return ActionsJobLog{}, providerError("provider_unavailable", "The provider adapter is unavailable.", 0, 0, false)
	}
	ctx, cancel := context.WithTimeout(ctx, jobLogReadLimit)
	defer cancel()
	// The log endpoint is name-based; check the durable numeric binding
	// around it before opening the independently authenticated storage URL.
	bound, err := g.Repository(ctx, repositoryID)
	if err != nil {
		return ActionsJobLog{}, err
	}
	if !strings.EqualFold(bound.FullName, repository) {
		return ActionsJobLog{}, invalidResponse(false, http.StatusOK)
	}
	_, headers, status, err := g.requestBytes(ctx, http.MethodGet, "/repos/"+bound.FullName+"/actions/jobs/"+strconv.FormatInt(jobID, 10)+"/logs", nil, nil)
	if err != nil {
		return ActionsJobLog{}, err
	}
	if status != http.StatusFound && status != http.StatusTemporaryRedirect {
		return ActionsJobLog{}, statusError(&http.Response{StatusCode: status, Header: headers}, false)
	}
	location, err := url.Parse(headers.Get("Location"))
	if err != nil || !g.jobLogStorage(location) {
		return ActionsJobLog{}, invalidResponse(false, status)
	}
	confirmed, err := g.Repository(ctx, repositoryID)
	if err != nil {
		return ActionsJobLog{}, err
	}
	if !strings.EqualFold(confirmed.FullName, bound.FullName) {
		return ActionsJobLog{}, invalidResponse(false, http.StatusOK)
	}
	var out ActionsJobLog
	if offset >= 0 {
		out, err = readJobLogPage(ctx, location, offset)
	} else if scanFrom >= 0 {
		out, err = readJobLogExcerptFrom(ctx, location, scanFrom)
	} else {
		out, err = readJobLogExcerpt(ctx, location)
	}
	if err != nil {
		return ActionsJobLog{}, err
	}
	out.JobID = jobID
	return out, nil
}

// jobLogRange reads one byte range. It reports the range start and the whole
// log size; a server without range support answers 200 with the whole log.
// Any other answer must cover exactly the requested bytes that exist: scans
// place their offsets and detect cut lines from that.
func jobLogRange(ctx context.Context, location *url.URL, spec string) (*http.Response, int64, int64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, 0, 0, invalidResponse(false, 0)
	}
	request.Header.Set("User-Agent", "FireController")
	request.Header.Set("Range", spec)
	response, err := jobLogClient.Do(request)
	if err != nil {
		return nil, 0, 0, providerTransportError(ctx, err, false)
	}
	switch response.StatusCode {
	case http.StatusOK:
		return response, 0, response.ContentLength, nil
	case http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
		start, total, ok := contentRange(response.Header.Get("Content-Range"))
		first, last, valid := requestedLogRange(spec, total)
		if ok && valid && start == first && (response.StatusCode == http.StatusRequestedRangeNotSatisfiable) == (first == total) &&
			(first == total || response.ContentLength < 0 || response.ContentLength == last-first+1) &&
			(first == total || strings.HasPrefix(response.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(first, 10)+"-"+strconv.FormatInt(last, 10)+"/")) {
			if first < total {
				response.Body = &jobLogRangeBody{ReadCloser: response.Body, left: last - first + 1}
			}
			return response, start, total, nil
		}
		response.Body.Close()
		return nil, 0, 0, invalidResponse(false, response.StatusCode)
	}
	response.Body.Close()
	return nil, 0, 0, statusError(response, false)
}

var errJobLogRangeExceeded = errors.New("job log body exceeds declared range")

// A short read may still yield a resumable prefix. Extra bytes invalidate
// the response, even when a page or prefix reader stops at the declared end.
type jobLogRangeBody struct {
	io.ReadCloser
	left int64
}

func (b *jobLogRangeBody) Read(p []byte) (int, error) {
	if b.left == 0 {
		return 0, io.EOF
	}
	n, err := b.ReadCloser.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)
	if err == io.EOF && b.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if b.left == 0 && err == nil {
		// Check EOF before handing off the final chunk. An outer limit
		// reader may never make another call.
		var extra [1]byte
		if _, err = io.ReadFull(b.ReadCloser, extra[:]); err == nil {
			return 0, errJobLogRangeExceeded
		}
	}
	return n, err
}

// requestedLogRange resolves a "bytes=a-b", "bytes=a-" or "bytes=-n" request
// against the log size. First equals total when no requested byte exists.
func requestedLogRange(spec string, total int64) (first, last int64, ok bool) {
	from, to, ok := strings.Cut(strings.TrimPrefix(spec, "bytes="), "-")
	last = total - 1
	if from == "" {
		length, err := strconv.ParseInt(to, 10, 64)
		return max(0, total-length), last, ok && err == nil
	}
	first, err := strconv.ParseInt(from, 10, 64)
	if err == nil && to != "" {
		var through int64
		through, err = strconv.ParseInt(to, 10, 64)
		last = min(last, through)
	}
	return min(first, total), last, ok && err == nil
}

// contentRange parses "bytes a-b/total" and "bytes */total".
func contentRange(value string) (int64, int64, bool) {
	spec, ok := strings.CutPrefix(value, "bytes ")
	if !ok {
		return 0, 0, false
	}
	span, size, ok := strings.Cut(spec, "/")
	total, err := strconv.ParseInt(size, 10, 64)
	if !ok || err != nil || total < 0 {
		return 0, 0, false
	}
	if span == "*" {
		return total, total, true
	}
	first, _, ok := strings.Cut(span, "-")
	start, err := strconv.ParseInt(first, 10, 64)
	if !ok || err != nil || start < 0 || start > total {
		return 0, 0, false
	}
	return start, total, true
}

func readJobLogPage(ctx context.Context, location *url.URL, offset int64) (ActionsJobLog, error) {
	// The byte before tells whether a line starts at offset; if not, the page
	// starts at the next line.
	response, start, total, err := jobLogRange(ctx, location, "bytes="+strconv.FormatInt(max(0, offset-1), 10)+"-"+strconv.FormatInt(offset+jobLogPageRead-1, 10))
	if err != nil {
		return ActionsJobLog{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return ActionsJobLog{TotalBytes: total, NextOffset: -1, ResumeOffset: -1}, nil
	}
	return scanJobLogPageResponse(ctx, response, start, total, offset, jobLogStreamLimit)
}

func scanJobLogPageResponse(ctx context.Context, response *http.Response, start, total, offset, streamLimit int64) (ActionsJobLog, error) {
	ranged := response.StatusCode == http.StatusPartialContent
	unframed := response.StatusCode == http.StatusOK && !jobLogHasFramedEOF(response)
	return scanJobLogPageWithinFraming(ctx, response.Body, start, total, offset, ranged, streamLimit, unframed)
}

func scanJobLogPage(ctx context.Context, body io.Reader, start, total, offset int64, ranged bool) (ActionsJobLog, error) {
	return scanJobLogPageWithin(ctx, body, start, total, offset, ranged, jobLogStreamLimit)
}

func scanJobLogPageWithin(ctx context.Context, body io.Reader, start, total, offset int64, ranged bool, streamLimit int64) (ActionsJobLog, error) {
	return scanJobLogPageWithinFraming(ctx, body, start, total, offset, ranged, streamLimit, false)
}

func scanJobLogPageWithinFraming(ctx context.Context, body io.Reader, start, total, offset int64, ranged bool, streamLimit int64, unframed bool) (ActionsJobLog, error) {
	lookbehind := offset - start // at most one byte of a range read
	cutLast := ranged && total-offset > jobLogPageRead
	var window *io.LimitedReader
	if cutLast && lookbehind <= 1 {
		window = &io.LimitedReader{R: body, N: jobLogPageRead + lookbehind}
		body = window
	}
	// Only a full-response page may stop early. A declared size over the
	// absolute prefix limit still needs the existing cap bookkeeping.
	stopAtPage := !ranged && (total < 0 || total <= streamLimit)
	out, end, err := scanJobLogWithinMode(body, start, offset, false, cutLast || unframed, streamLimit, stopAtPage)
	if errors.Is(err, errJobLogRangeExceeded) {
		return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
	}
	if err != nil && len(out.Page) == 0 {
		return ActionsJobLog{}, providerTransportError(ctx, err, false)
	}
	if err == nil && window != nil && window.N == 0 && end <= offset && len(out.Page) == 0 {
		return ActionsJobLog{NextOffset: -1, ResumeOffset: -1}, ErrJobLogLineExceedsPageWindow
	}
	if !ranged && out.streamBytes >= streamLimit && (out.Truncated || err != nil || end < total || unframed) {
		out.Truncated = true
		// Paging may continue within the proven prefix, not past its fixed cap.
		if out.NextOffset >= streamLimit {
			out.NextOffset = -1
		}
	} else if out.NextOffset < 0 && end >= offset && (end < total || total < 0 && err != nil && !out.Truncated && len(out.Page) > 0) {
		out.NextOffset = end // the fetched range or the deadline ended first
	}
	if ranged {
		out.TotalBytes = total
	} else if total >= 0 {
		out.StorageTotalBytes = &total
		out.TotalBytesUnknown = !out.Truncated && err == nil && end != total && (!out.pageStopped || end > total)
		if out.TotalBytesUnknown {
			out.StorageTotalBytes = nil
		}
	} else if out.Truncated || err != nil || out.pageStopped {
		out.TotalBytesUnknown = true
	}
	if unframed {
		out.StorageTotalBytes, out.TotalBytesUnknown = nil, true
		if out.NextOffset < 0 && !out.Truncated {
			if end <= offset || len(out.Page) == 0 {
				return ActionsJobLog{}, invalidResponse(false, http.StatusOK)
			}
			out.NextOffset = end
		}
	}
	out.ResumeOffset = -1
	return out, nil
}

func readJobLogExcerpt(ctx context.Context, location *url.URL) (ActionsJobLog, error) {
	return readJobLogExcerptWithRange(ctx, location, jobLogRange)
}

func readJobLogExcerptWithRange(ctx context.Context, location *url.URL, readRange func(context.Context, *url.URL, string) (*http.Response, int64, int64, error)) (ActionsJobLog, error) {
	return readJobLogExcerptWithRangeWithin(ctx, location, readRange, jobLogStreamLimit)
}

func readJobLogExcerptWithRangeWithin(ctx context.Context, location *url.URL, readRange func(context.Context, *url.URL, string) (*http.Response, int64, int64, error), streamLimit int64) (ActionsJobLog, error) {
	tailCtx, cancel := context.WithTimeout(ctx, jobLogTailLimit)
	defer cancel()
	// The one framing byte precedes the existing payload window. Only ask
	// for it when it fits the existing absolute raw-stream allowance.
	tailReadBytes := int64(jobLogTailBytes)
	if streamLimit > tailReadBytes {
		tailReadBytes++
	}
	response, start, total, err := readRange(tailCtx, location, "bytes=-"+strconv.FormatInt(tailReadBytes, 10))
	if err != nil {
		return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, readRange, streamLimit, err)
	}
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		response.Body.Close()
		if total == 0 {
			return ActionsJobLog{NextOffset: -1, ResumeOffset: -1}, nil
		}
		return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
	}
	if response.StatusCode == http.StatusOK && response.ContentLength > jobLogTailBytes {
		// Azure Blob storage ignores suffix ranges and sends the whole log; ask
		// again for the explicit last bytes now that the size is known.
		response.Body.Close()
		response, start, total, err = readRange(tailCtx, location, "bytes="+strconv.FormatInt(max(0, total-tailReadBytes), 10)+"-")
		if err != nil {
			return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, readRange, streamLimit, err)
		}
		if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			response.Body.Close()
			if total == 0 {
				return ActionsJobLog{NextOffset: -1, ResumeOffset: -1}, nil
			}
			return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
		}
	}
	if response.StatusCode == http.StatusOK {
		start = 0
	}
	unframed := response.StatusCode == http.StatusOK && !jobLogHasFramedEOF(response)
	skipFirst := start > 0
	var lookbehind int64
	if response.StatusCode == http.StatusPartialContent && skipFirst &&
		tailReadBytes > jobLogTailBytes && total-start == tailReadBytes {
		// A complete, correctly sized suffix supplies the preceding byte.
		// A narrower or changed range does not establish that boundary.
		var previous [1]byte
		n, readErr := io.ReadFull(response.Body, previous[:])
		lookbehind = int64(n)
		if readErr != nil {
			response.Body.Close()
			if errors.Is(readErr, errJobLogRangeExceeded) {
				return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
			}
			return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, readRange, streamLimit-lookbehind, providerTransportError(tailCtx, readErr, false))
		}
		start++
		skipFirst = previous[0] != '\n'
	}
	tail, tailEnd, err := scanJobLogWithin(response.Body, start, -1, skipFirst, unframed, streamLimit-lookbehind)
	// The framing byte is not a scanned log line, but is charged to raw I/O.
	tail.streamBytes += lookbehind
	response.Body.Close()
	if errors.Is(err, errJobLogRangeExceeded) {
		return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
	}
	if err != nil && tail.ScannedBytes == 0 {
		return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, readRange, streamLimit-tail.streamBytes, providerTransportError(tailCtx, err, false))
	}
	knownStorageTotal := total
	if response.StatusCode == http.StatusOK {
		total = max(total, tailEnd)
	}
	out := tail
	out.TotalBytes, out.ResumeOffset = total, -1
	if response.StatusCode == http.StatusOK {
		if knownStorageTotal >= 0 {
			out.StorageTotalBytes = &knownStorageTotal
			if !tail.Truncated && err == nil && tailEnd != knownStorageTotal {
				out.StorageTotalBytes = nil
				out.TotalBytesUnknown = true
			}
		} else if tail.Truncated || err != nil {
			out.TotalBytesUnknown = true
		}
	}
	if unframed {
		out.StorageTotalBytes, out.TotalBytesUnknown = nil, true
		if tail.streamBytes >= streamLimit {
			out.Truncated = true
		} else if tailEnd > 0 {
			out.ResumeOffset = tailEnd
		} else {
			return ActionsJobLog{}, invalidResponse(false, http.StatusOK)
		}
		return out, nil
	}
	if start == 0 && err == nil {
		if response.StatusCode == http.StatusOK && tail.streamBytes >= streamLimit && tailEnd < total {
			out.Truncated = true
		}
		return out, nil
	}
	if err != nil {
		// An unranged response cannot resume beyond its absolute prefix budget.
		if response.StatusCode == http.StatusOK && tail.streamBytes >= streamLimit {
			out.Truncated = true
		} else {
			// The end itself could not be read in time. The earliest unscanned
			// byte is the log's start unless this read began there.
			out.ResumeOffset = tailEnd
			if start > 0 {
				out.ResumeOffset = 0
			}
		}
		return out, nil
	}
	// Scan the start of the log, up to the tail's first whole line, with the
	// time that is left; whatever it reaches is kept.
	head := ActionsJobLog{}
	headEnd := int64(0)
	headUnranged := false
	// Reserve the same one byte from the head allowance as well, so the
	// two-request aggregate maximum has not grown.
	headLimit := streamLimit - lookbehind
	if ctx.Err() == nil && tail.scanFrom > 0 {
		response, _, headTotal, rangeErr := readRange(ctx, location, "bytes=0-"+strconv.FormatInt(tail.scanFrom-1, 10))
		if rangeErr == nil {
			// Known, conflicting sizes cannot describe one combined diagnostic.
			if headTotal >= 0 && total >= 0 && headTotal != total {
				response.Body.Close()
				return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
			}
			// Storage can ignore the Range header and send the entire log.
			// Keep the head and already-counted tail on disjoint intervals.
			headUnranged = response.StatusCode == http.StatusOK
			head, headEnd, err = scanJobLogWithin(io.LimitReader(response.Body, tail.scanFrom), 0, -1, false, tail.scanFrom < total, headLimit)
			response.Body.Close()
			if errors.Is(err, errJobLogRangeExceeded) {
				return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
			}
		}
	}
	if headEnd < tail.scanFrom {
		if headUnranged && head.streamBytes >= headLimit {
			out.Truncated = true
		} else {
			out.ResumeOffset = headEnd
		}
	}
	out.Truncated = out.Truncated || head.Truncated
	out.TotalLines += head.TotalLines
	out.Failures += head.Failures
	out.ScannedBytes += head.ScannedBytes
	if headEnd == tail.scanFrom && !head.Truncated {
		// The end can hold fewer whole lines than a full tail.
		joined := append(head.Tail, tail.Tail...)
		out.Tail = joined[max(0, len(joined)-JobLogTailLines):]
	}
	// Keep the earliest and the latest windows of both scans together.
	stitchJobLogBoundary(head.Excerpts, &head, headEnd, &tail)
	windows := append(append([][]ActionsJobLogLine{}, head.Excerpts...), tail.Excerpts...)
	marks := append(append([]int64{}, head.MoreMarks...), tail.MoreMarks...)
	if last := len(windows) - JobLogLastExcerpts; last > JobLogFirstExcerpts {
		for _, window := range windows[JobLogFirstExcerpts:last] {
			marks = append(marks, FirstJobLogFailure(window))
		}
		windows = append(windows[:JobLogFirstExcerpts], windows[last:]...)
	}
	slices.Sort(marks)
	out.Excerpts, out.MoreMarks = windows, marks
	if len(out.MoreMarks) > JobLogMaxMarks {
		out.MoreMarks = out.MoreMarks[:JobLogMaxMarks]
	}
	return out, nil
}

// A timed-out suffix may fall back to the head only within the original parent
// request's remaining time and the existing absolute stream limit.
func readJobLogHeadAfterTailTimeout(ctx, tailCtx context.Context, location *url.URL, readRange func(context.Context, *url.URL, string) (*http.Response, int64, int64, error), streamLimit int64, tailErr error) (ActionsJobLog, error) {
	if streamLimit > 0 && errors.Is(tailCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		head, err := readJobLogExcerptFromRangeWithin(ctx, location, 0, streamLimit, readRange)
		if err == nil && (head.TotalLines > 0 || head.TotalBytes == 0 && !head.TotalBytesUnknown && !head.Truncated && head.ResumeOffset < 0) {
			return head, nil
		}
	}
	return ActionsJobLog{}, tailErr
}

// The HTTP client can establish a complete response through declared length,
// chunked encoding, or HTTP/2 framing. A bare HTTP/1 connection close cannot.
func jobLogHasFramedEOF(response *http.Response) bool {
	return response.ContentLength >= 0 || slices.Contains(response.TransferEncoding, "chunked") || response.ProtoMajor >= 2
}

// stitchJobLogBoundary only pads a window clipped by adjacent whole-line scans.
// It does not join distinct failure windows or change scan coverage and offsets.
func stitchJobLogBoundary(first [][]ActionsJobLogLine, head *ActionsJobLog, headEnd int64, tail *ActionsJobLog) {
	if headEnd != tail.scanFrom || head.Truncated || tail.Truncated {
		return
	}
	if head.boundary.pendingAfter > 0 {
		// A pending head window is the last head excerpt; don't extend it if
		// it wasn't selected, or append lines belonging to a tail window.
		if len(first) == 0 || len(first) != len(head.Excerpts) {
			return
		}
		window := first[len(first)-1]
		for i, line := range tail.boundary.leading {
			if i == head.boundary.pendingAfter ||
				len(tail.Excerpts) > 0 && line.Offset >= tail.Excerpts[0][0].Offset {
				break
			}
			window = append(window, line)
		}
		first[len(first)-1] = window
		return
	}
	if len(tail.Excerpts) == 0 || len(head.boundary.before) == 0 {
		return
	}
	window := tail.Excerpts[0]
	if window[0].Offset != tail.scanFrom {
		return // tail's first window already has all its preceding context
	}
	for i, line := range tail.boundary.leading {
		if line.Offset == tail.boundary.firstFailure {
			count := min(JobLogContextBefore-i, len(head.boundary.before), JobLogWindowLines-len(window))
			if count > 0 {
				prefix := head.boundary.before[len(head.boundary.before)-count:]
				tail.Excerpts[0] = append(append([]ActionsJobLogLine{}, prefix...), window...)
			}
			return
		}
	}
}

// readJobLogExcerptFrom continues an excerpt scan from a resume offset to the
// end of the log. A ranged reply must prove the complete suffix. If storage
// ignores the range, a partial prefix can still advance the resume offset.
func readJobLogExcerptFrom(ctx context.Context, location *url.URL, from int64) (ActionsJobLog, error) {
	return readJobLogExcerptFromRangeWithin(ctx, location, from, jobLogStreamLimit, jobLogRange)
}

func readJobLogExcerptFromRangeWithin(ctx context.Context, location *url.URL, from, streamLimit int64, readRange func(context.Context, *url.URL, string) (*http.Response, int64, int64, error)) (ActionsJobLog, error) {
	// The byte before tells a whole line from a position inside one.
	readStart := max(0, from-1)
	response, _, total, err := readRange(ctx, location, "bytes="+strconv.FormatInt(readStart, 10)+"-")
	if err != nil {
		return ActionsJobLog{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return ActionsJobLog{TotalBytes: total, NextOffset: -1, ResumeOffset: -1}, nil
	}
	if response.StatusCode == http.StatusPartialContent {
		if total-readStart > streamLimit {
			return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
		}
		return scanTerminalJobLogExcerpt(response.Body, response.Header.Get("Content-Range"), readStart, from > 0)
	}
	// Storage ignored the Range header: scan from the start with exact offsets.
	unframed := response.StatusCode == http.StatusOK && !jobLogHasFramedEOF(response)
	out, err := scanUnrangedJobLogExcerptFromWithinFraming(ctx, response.Body, from, streamLimit, unframed)
	if err == nil && total >= 0 && !unframed {
		out.StorageTotalBytes = &total
		out.TotalBytesUnknown = false
		if !out.Truncated && out.ResumeOffset < 0 && out.TotalBytes != total {
			out.StorageTotalBytes = nil
			out.TotalBytesUnknown = true
		}
	}
	return out, err
}

func scanUnrangedJobLogExcerptFrom(ctx context.Context, body io.Reader, from int64) (ActionsJobLog, error) {
	return scanUnrangedJobLogExcerptFromWithin(ctx, body, from, jobLogStreamLimit)
}

func scanUnrangedJobLogExcerptFromWithin(ctx context.Context, body io.Reader, from, streamLimit int64) (ActionsJobLog, error) {
	return scanUnrangedJobLogExcerptFromWithinFraming(ctx, body, from, streamLimit, false)
}

func scanUnrangedJobLogExcerptFromWithinFraming(ctx context.Context, body io.Reader, from, streamLimit int64, unframed bool) (ActionsJobLog, error) {
	// An ignored range starts at byte zero. Discard the prefix within the
	// original stream allowance, retaining just its last framing byte.
	prefix := min(from, streamLimit)
	var consumed int64
	skipFirst := false
	if prefix > 0 {
		var err error
		consumed, err = io.CopyN(io.Discard, body, prefix-1)
		if err == nil {
			var previous [1]byte
			var n int
			n, err = io.ReadFull(body, previous[:])
			consumed += int64(n)
			skipFirst = previous[0] != '\n'
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if unframed {
					return ActionsJobLog{}, invalidResponse(false, http.StatusOK)
				}
				return ActionsJobLog{TotalBytes: consumed, NextOffset: -1, ResumeOffset: -1, scanFrom: consumed, streamBytes: consumed}, nil
			}
			return ActionsJobLog{}, providerTransportError(ctx, err, false)
		}
	}
	out, end, err := scanJobLogWithin(body, consumed, -1, skipFirst, unframed, streamLimit-consumed)
	out.streamBytes += consumed
	// No new bytes at the requested resume point: do not advertise a cursor
	// that would only repeat an earlier or the same scan.
	if err != nil && (out.ScannedBytes == 0 || end <= from) {
		return ActionsJobLog{}, providerTransportError(ctx, err, false)
	}
	if unframed && !out.Truncated && end <= from {
		return ActionsJobLog{}, invalidResponse(false, http.StatusOK)
	}
	out.ResumeOffset = -1
	if out.streamBytes >= streamLimit && (out.Truncated || err != nil || unframed) {
		out.Truncated = true
	} else if err != nil || unframed {
		out.ResumeOffset = end
	}
	out.TotalBytesUnknown = out.Truncated || err != nil || unframed
	return out, nil
}

// scanTerminalJobLogExcerpt admits one complete suffix only. A shorter range
// cannot prove log EOF, and this adapter has no representation-bound cursor.
func scanTerminalJobLogExcerpt(body io.Reader, frame string, requestedStart int64, lookbehind bool) (ActionsJobLog, error) {
	start, total, ok := contentRange(frame)
	spec, _, hasSize := strings.Cut(frame, "/")
	_, last, hasEnd := strings.Cut(spec, "-")
	lastByte, endErr := strconv.ParseInt(last, 10, 64)
	if !ok || !hasSize || !hasEnd || endErr != nil || start != requestedStart ||
		start >= total || lastByte != total-1 || total-start > jobLogStreamLimit {
		return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
	}
	// Continue to actual EOF, allowing only one bounded extra byte to
	// distinguish an oversized body from an exact framing witness.
	bound := &io.LimitedReader{R: body, N: total - start + 1}
	var lines io.Reader = bound
	skipFirst := false
	if lookbehind {
		var previous [1]byte
		if _, err := io.ReadFull(bound, previous[:]); err != nil {
			return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
		}
		start, skipFirst = start+1, previous[0] != '\n'
	}
	out, end, err := scanJobLog(lines, start, -1, skipFirst, false)
	if err != nil || bound.N != 1 || end != total || out.Truncated {
		return ActionsJobLog{}, invalidResponse(false, http.StatusPartialContent)
	}
	return out, nil
}

// FirstJobLogFailure is the offset of a window's first failure line.
func FirstJobLogFailure(window []ActionsJobLogLine) int64 {
	for _, line := range window {
		if line.Failure {
			return line.Offset
		}
	}
	return window[0].Offset
}

// Signed log storage is HTTPS on GitHub's result stores; a test server on the
// API host is also accepted.
func (g *GitHub) jobLogStorage(location *url.URL) bool {
	if location == nil || location.User != nil || location.Host == "" {
		return false
	}
	host := strings.ToLower(location.Hostname())
	if location.Scheme == "https" && (strings.HasSuffix(host, ".blob.core.windows.net") || strings.HasSuffix(host, ".actions.githubusercontent.com")) {
		return true
	}
	base, err := url.Parse(g.baseURL)
	return err == nil && base.Host == location.Host && base.Scheme == location.Scheme
}

// The caller's context bounds each read; there is no separate client timeout.
var jobLogClient = &http.Client{
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}
