package reviewprovider

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"math"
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
	jobLogTailBytes     = 2 << 20   // bytes read from the end of the log
	jobLogPageRead      = 256 << 10 // bytes fetched for one page
)

var (
	jobLogReadLimit = 14 * time.Second // whole read, inside the 20 s diagnostic budget
	jobLogTailLimit = 6 * time.Second  // the end of the log is read first
)

// ActionsJobLogLine is one log line and the byte offset where it starts.
type ActionsJobLogLine struct {
	Offset int64
	Text   string
}

// ActionsJobLog is a bounded, read-only view of one job log. An excerpt read
// returns windows around failure lines plus the tail (from a scan start, when
// resuming); a paged read returns whole lines from an offset with the next
// offset to continue.
type ActionsJobLog struct {
	JobID      int64
	TotalBytes int64 // -1 when neither storage nor a verified EOF established the log size
	TotalLines int64 // whole lines scanned, not necessarily the entire log
	Truncated  bool  // the scan reached its bound or the independent reads cannot be joined
	Failures   int64
	Excerpts   [][]ActionsJobLogLine
	MoreMarks  []int64 // first-failure offsets of windows left out between the earliest and latest
	Tail       []ActionsJobLogLine
	Page       []ActionsJobLogLine
	NextOffset int64 // -1 at EOF or when Truncated and no continuation is available
	// An excerpt read scans the end of the log first, then as much of the start
	// as time allows. ResumeOffset is the first unscanned byte (-1 when every
	// byte was scanned, or when Truncated and storage does not support continuing
	// beyond the bound); page from it to read the rest.
	ResumeOffset          int64
	ScannedBytes          int64
	PageSkippedBytes      int64   // complete prefix bytes scanned before the first returned page line
	ExcerptFailureOffsets []int64 `json:"-"` // first failure in each retained excerpt
	consumedThrough       int64   // absolute byte position, including an unverified last line
	scanFrom              int64   // start of the first whole line scanned
	confirmedEmpty        bool    // storage independently confirmed a zero-length log
}

var jobLogMarkers = [][]byte{[]byte("##[error]"), []byte("FAILURE:"), []byte("* What went wrong:"), []byte(" FAILED"), []byte("Error: "), []byte("error: ")}

func jobLogFailure(line []byte) bool {
	for _, marker := range jobLogMarkers {
		if bytes.Contains(line, marker) {
			return true
		}
	}
	return false
}

func jobLogText(line []byte, complete bool) string {
	if complete {
		line = bytes.TrimRight(line, "\r\n")
	}
	text := strings.ToValidUTF8(string(line), "�")
	if len(text) > JobLogLineBytes {
		cut := JobLogLineBytes
		for cut > 0 && text[cut]&0xC0 == 0x80 { // keep UTF-8 whole
			cut--
		}
		return text[:cut] + "…"
	}
	if !complete || len(line) > JobLogLineBytes {
		// Replacement can shrink a long run of malformed bytes. Keep
		// marking the preview as shortened when the raw line was long.
		return text + "…"
	}
	return text
}

// ScanActionsJobLog reads all of r once. Memory stays bounded by the context
// window, the excerpt and page limits, and one buffered line.
func ScanActionsJobLog(r io.Reader, offset int64) (ActionsJobLog, error) {
	out, _, err := scanJobLog(r, 0, offset, false, false, false)
	return out, err
}

// scanJobLog scans one byte range of a log that starts at base. skipFirst drops
// a leading partial line; cutLast drops a trailing line with no newline because
// the range ended inside it. It returns what it scanned even when the read
// fails, with end as the first byte not covered by a whole scanned line.
func scanJobLog(r io.Reader, base, offset int64, skipFirst, cutLast, stopAtNext bool) (ActionsJobLog, int64, error) {
	return scanJobLogWithLimit(r, base, offset, skipFirst, cutLast, stopAtNext, jobLogStreamLimit)
}

// A validated partial response is itself bounded to the requested prefix.
// Keep a separate limit for a full response that ignored the Range request.
func scanJobLogHead(response *http.Response, prefixEnd int64, cutLast bool) (ActionsJobLog, int64) {
	var reader io.Reader = response.Body
	if response.StatusCode == http.StatusOK {
		reader = io.LimitReader(reader, prefixEnd)
	}
	head, end, err := scanJobLog(reader, 0, -1, false, cutLast, false)
	if response.StatusCode == http.StatusPartialContent && err != nil {
		// The complete range was not verified. Do not blend its excerpts
		// or line counts with the independently retained suffix.
		return ActionsJobLog{}, 0
	}
	return head, end
}

func scanJobLogWithLimit(r io.Reader, base, offset int64, skipFirst, cutLast, stopAtNext bool, limit int64) (ActionsJobLog, int64, error) {
	out := ActionsJobLog{NextOffset: -1, ResumeOffset: -1, consumedThrough: base}
	reader := bufio.NewReaderSize(io.LimitReader(r, limit+1), 64<<10)
	var before []ActionsJobLogLine // ring of recent lines for excerpt context
	var tail []ActionsJobLogLine
	var current []ActionsJobLogLine // the open excerpt window
	after, pageBytes := 0, 0
	var currentMark int64
	position := base
	var failure error
	for {
		line, size, failureLine, err := readJobLogLine(reader, offset < 0)
		out.consumedThrough = position + size
		if size > limit-(position-base) {
			out.Truncated = true
			if out.TotalLines == 0 {
				out.scanFrom = position
			}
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
					text := jobLogText(line, size == int64(len(line)))
					if pageBytes > 0 && pageBytes+len(text)+1 > JobLogPageBytes {
						out.NextOffset = start
						if stopAtNext {
							position = start
							out.TotalLines--
							break
						}
					} else {
						out.Page = append(out.Page, ActionsJobLogLine{start, text})
						pageBytes += len(text) + 1
					}
				}
			} else {
				entry := ActionsJobLogLine{start, jobLogText(line, size == int64(len(line)))}
				if failureLine {
					out.Failures++
				}
				switch {
				case current != nil:
					current = append(current, entry)
					if failureLine {
						after = JobLogContextAfter
					} else {
						after--
					}
				case failureLine:
					current = append(append([]ActionsJobLogLine{}, before...), entry)
					currentMark = start
					after = JobLogContextAfter
				}
				if current != nil && (after == 0 || len(current) >= JobLogWindowLines) {
					out.keepExcerpt(current, currentMark)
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
		out.keepExcerpt(current, currentMark)
	}
	out.TotalBytes, out.ScannedBytes = position, position-out.scanFrom
	if offset < 0 {
		out.Tail = tail
	} else if len(out.Page) > 0 {
		out.PageSkippedBytes = out.Page[0].Offset - out.scanFrom
	}
	return out, position, failure
}

// keepExcerpt keeps the earliest windows and a ring of the latest; a window
// dropped from the middle leaves its first failure line's offset for paging.
func (out *ActionsJobLog) keepExcerpt(window []ActionsJobLogLine, mark int64) {
	out.Excerpts = append(out.Excerpts, window)
	out.ExcerptFailureOffsets = append(out.ExcerptFailureOffsets, mark)
	if len(out.Excerpts) <= JobLogFirstExcerpts+JobLogLastExcerpts {
		return
	}
	if len(out.MoreMarks) < JobLogMaxMarks {
		out.MoreMarks = append(out.MoreMarks, out.ExcerptFailureOffsets[JobLogFirstExcerpts])
	}
	out.Excerpts = append(out.Excerpts[:JobLogFirstExcerpts], out.Excerpts[JobLogFirstExcerpts+1:]...)
	out.ExcerptFailureOffsets = append(out.ExcerptFailureOffsets[:JobLogFirstExcerpts], out.ExcerptFailureOffsets[JobLogFirstExcerpts+1:]...)
}

// readJobLogLine counts the entire line and detects markers even when they
// span buffered chunks. Only a bounded prefix is returned for display.
func readJobLogLine(r *bufio.Reader, detect bool) ([]byte, int64, bool, error) {
	var line, boundary []byte
	var size int64
	var failure bool
	for {
		chunk, err := r.ReadSlice('\n')
		size += int64(len(chunk))
		if keep := 2*JobLogLineBytes - len(line); keep > 0 {
			line = append(line, chunk[:min(keep, len(chunk))]...)
		}
		if detect && !failure {
			if len(boundary) > 0 {
				// Append only the prefix needed to detect a seam-straddling marker.
				seam := append(boundary, chunk[:min(len(chunk), len(boundary))]...)
				failure = jobLogFailure(seam)
			}
			failure = failure || jobLogFailure(chunk)
			if err == bufio.ErrBufferFull && !failure {
				if boundary == nil {
					overlap := 0
					for _, marker := range jobLogMarkers {
						overlap = max(overlap, len(marker)-1)
					}
					boundary = make([]byte, overlap, 2*overlap)
				}
				copy(boundary, chunk[len(chunk)-len(boundary):])
			}
		}
		if err != bufio.ErrBufferFull {
			return line, size, failure, err
		}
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
	// The documented log endpoint is name-based. Use the existing numeric
	// repository identity read on both sides of that request, before opening
	// signed storage. A stale name or a rename observed in flight fails closed.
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

// jobLogRange reads one byte range. It reports the range start, exclusive
// end and whole log size; a server without range support answers 200 with the whole log.
func jobLogRange(ctx context.Context, location *url.URL, spec string) (*http.Response, int64, int64, int64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, 0, 0, 0, invalidResponse(false, 0)
	}
	request.Header.Set("User-Agent", "FireController")
	request.Header.Set("Range", spec)
	response, err := jobLogClient.Do(request)
	if err != nil {
		return nil, 0, 0, 0, providerTransportError(ctx, err, false)
	}
	switch response.StatusCode {
	case http.StatusOK:
		return response, 0, response.ContentLength, response.ContentLength, nil
	case http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
		start, end, total, ok := contentRange(response.Header.Get("Content-Range"))
		if ok && ((response.StatusCode == http.StatusPartialContent && start < end && validPartialJobLogRange(spec, start, end, total)) ||
			(response.StatusCode == http.StatusRequestedRangeNotSatisfiable && start == end && validUnsatisfiedJobLogRange(spec, total))) {
			if response.StatusCode == http.StatusPartialContent {
				if response.ContentLength >= 0 && response.ContentLength != end-start {
					response.Body.Close()
					return nil, 0, 0, 0, invalidResponse(false, response.StatusCode)
				}
				response.Body = &jobLogRangeBody{body: response.Body, remaining: end - start, framed: jobLogHasFramedEOF(response)}
			}
			return response, start, end, total, nil
		}
		response.Body.Close()
		return nil, 0, 0, 0, invalidResponse(false, response.StatusCode)
	}
	response.Body.Close()
	return nil, 0, 0, 0, statusError(response, false)
}

// validPartialJobLogRange checks that a provider's advertised byte window
// fits inside the range we requested. The scanner's independent cap still
// applies to open-ended ranges and responses without range support.
func validPartialJobLogRange(spec string, start, end, total int64) bool {
	span, ok := strings.CutPrefix(spec, "bytes=")
	if !ok {
		return false
	}
	first, last, ok := strings.Cut(span, "-")
	if !ok {
		return false
	}
	if first == "" {
		length, err := strconv.ParseInt(last, 10, 64)
		return err == nil && length > 0 && start >= max(0, total-length)
	}
	from, err := strconv.ParseInt(first, 10, 64)
	if err != nil || start != from {
		return false
	}
	if last == "" {
		return true
	}
	through, err := strconv.ParseInt(last, 10, 64)
	return err == nil && end-1 <= through
}

// validUnsatisfiedJobLogRange checks only the range forms generated above:
// a positive suffix can always read a nonempty log; an absolute range can
// fail as unsatisfiable only if its first byte lies beyond the log.
func validUnsatisfiedJobLogRange(spec string, total int64) bool {
	span, ok := strings.CutPrefix(spec, "bytes=")
	if !ok {
		return false
	}
	first, last, ok := strings.Cut(span, "-")
	if !ok {
		return false
	}
	if first == "" {
		length, err := strconv.ParseInt(last, 10, 64)
		return err == nil && length > 0 && total == 0
	}
	start, err := strconv.ParseInt(first, 10, 64)
	return err == nil && start >= total
}

// jobLogRangeBody exposes only the advertised bytes and reports a clean
// end only after the HTTP body proves framed EOF at that exact boundary.
type jobLogRangeBody struct {
	body      io.ReadCloser
	remaining int64
	framed    bool
	terminal  error
}

func (r *jobLogRangeBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.terminal != nil {
		return 0, r.terminal
	}
	if r.remaining == 0 {
		// A one-byte lookahead asks the underlying body to finish framing,
		// but never releases bytes outside the advertised range to callers.
		var extra [1]byte
		n, err := r.body.Read(extra[:])
		if n != 0 || err == nil || err == io.EOF && !r.framed {
			err = io.ErrUnexpectedEOF
		}
		r.terminal = err
		return 0, err
	}
	n, err := r.body.Read(p[:min(int64(len(p)), r.remaining)])
	r.remaining -= int64(n)
	if err == io.EOF && (r.remaining != 0 || !r.framed) {
		err = io.ErrUnexpectedEOF
	}
	r.terminal = err
	return n, err
}

func (r *jobLogRangeBody) Close() error { return r.body.Close() }

// contentRange parses "bytes a-b/total" and "bytes */total".
func contentRange(value string) (int64, int64, int64, bool) {
	spec, ok := strings.CutPrefix(value, "bytes ")
	if !ok {
		return 0, 0, 0, false
	}
	span, size, ok := strings.Cut(spec, "/")
	total, err := strconv.ParseInt(size, 10, 64)
	if !ok || err != nil || total < 0 {
		return 0, 0, 0, false
	}
	if span == "*" {
		return total, total, total, true
	}
	first, last, ok := strings.Cut(span, "-")
	start, err := strconv.ParseInt(first, 10, 64)
	end, endErr := strconv.ParseInt(last, 10, 64)
	if !ok || err != nil || endErr != nil || start < 0 || end < start || end >= total {
		return 0, 0, 0, false
	}
	return start, end + 1, total, true
}

// jobLogProbeAccounting tracks bytes in an independently framed response
// when a preceding range probe supplied a size.
type jobLogProbeAccounting struct {
	reader         io.Reader
	expected, read int64
}

func (w *jobLogProbeAccounting) Read(p []byte) (int, error) {
	n, err := w.reader.Read(p)
	w.read += int64(n)
	return n, err
}

// A bounded scan's end is not a size unless the scan actually reached EOF.
func jobLogExactByteTotal(reported, end int64, reachedEOF bool) int64 {
	if reported < 0 && reachedEOF {
		return end
	}
	return reported
}

// A strong entity tag can bind byte ranges and a full response from the
// same storage URL. Weak, malformed or ambiguous fields cannot.
func jobLogStrongETag(response *http.Response) string {
	values := response.Header.Values("ETag")
	if len(values) != 1 {
		return ""
	}
	tag := values[0]
	if len(tag) < 2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return ""
	}
	for i := 1; i < len(tag)-1; i++ {
		if tag[i] < 0x21 || tag[i] == '"' || tag[i] == 0x7f {
			return ""
		}
	}
	return tag
}

// A partial read can corroborate the reported size without proving EOF.
func retainedJobLogProbeSize(total, end int64, witness *jobLogProbeAccounting) int64 {
	if total < 0 && witness != nil && end <= witness.expected && witness.read <= witness.expected {
		return witness.expected
	}
	return total
}

// A bounded one-byte probe can prove an exact size, including empty.
func probeJobLogSize(ctx context.Context, location *url.URL) (int64, string) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	response, _, _, size, err := jobLogRange(ctx, location, "bytes=0-0")
	if err != nil {
		return -1, ""
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusPartialContent && readJobLogProbeByte(response.Body) {
		return size, jobLogStrongETag(response)
	}
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable && size == 0 {
		return 0, jobLogStrongETag(response)
	}
	return -1, ""
}

func readJobLogProbeByte(body io.Reader) bool {
	var probeByte [1]byte
	if _, err := io.ReadFull(body, probeByte[:]); err != nil {
		return false
	}
	n, err := body.Read(probeByte[:])
	return n == 0 && err == io.EOF
}

func readJobLogPage(ctx context.Context, location *url.URL, offset int64) (ActionsJobLog, error) {
	readStart := max(offset-1, 0)
	// Budget the page from the requested offset, not the optional lookbehind.
	limit := min(offset, math.MaxInt64-(jobLogPageRead-1)) + (jobLogPageRead - 1)
	response, start, rangeEnd, total, err := jobLogRange(ctx, location, "bytes="+strconv.FormatInt(readStart, 10)+"-"+strconv.FormatInt(limit, 10))
	if err != nil {
		return ActionsJobLog{}, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return ActionsJobLog{TotalBytes: total, NextOffset: -1, ResumeOffset: -1}, nil
	}
	ranged := response.StatusCode == http.StatusPartialContent
	unframed := !ranged && !jobLogHasFramedEOF(response)
	if ranged && start != readStart {
		return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
	}
	var body io.Reader = response.Body
	skipFirst := false
	if ranged && start < offset {
		// The extra byte determines whether the requested offset is already
		// a line start. Do not emit the preceding byte as part of the page.
		reader := bufio.NewReader(body)
		previous, err := reader.ReadByte()
		if err != nil {
			return ActionsJobLog{}, providerTransportError(ctx, err, false)
		}
		body, start, skipFirst = reader, offset, previous != '\n'
	}
	out, end, err := scanJobLog(body, start, offset, skipFirst, unframed || ranged && rangeEnd < total, true)
	markUnresumableJobLogCap(&out, !ranged, unframed || err != nil || end < total, end, total, jobLogStreamLimit)
	if err != nil && len(out.Page) == 0 {
		return ActionsJobLog{}, providerTransportError(ctx, err, false)
	}
	if out.NextOffset < 0 && (err != nil || end < total || out.Truncated || unframed) {
		if end <= offset {
			rangeBody, _ := response.Body.(*jobLogRangeBody)
			if ranged && err == nil && rangeBody != nil && rangeBody.terminal == io.EOF &&
				rangeEnd < total && rangeEnd > offset && rangeEnd-1 == limit {
				// The complete, validated range was inside one oversized
				// line. Skip that fragment and let the next bounded page
				// continue looking for the newline without counting it.
				nextOffset := rangeEnd
				if limit-readStart >= jobLogPageRead {
					// The extra fetched byte only preserves a complete payload.
					// Keep the original cursor step for oversized fragments.
					nextOffset--
				}
				out.TotalBytes, out.Truncated, out.NextOffset = total, true, nextOffset
				return out, nil
			}
			if unframed && err == nil && !out.Truncated {
				return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
			}
			return ActionsJobLog{}, providerError("provider_response_too_large", "A complete log line did not fit in the bounded page read.", response.StatusCode, 0, false)
		}
		// An unranged response consumed this same prefix on every request;
		// the cap is absolute and cannot be resumed from this byte.
		if ranged || !out.Truncated {
			out.NextOffset = end
		}
	}
	out.TotalBytes = jobLogExactByteTotal(total, end, err == nil && !out.Truncated && !unframed && out.NextOffset < 0)
	out.ResumeOffset = -1
	return out, nil
}

// A response that ignored Range cannot advance past the absolute prefix cap.
// Verified EOF at that exact boundary is nevertheless a complete result.
func markUnresumableJobLogCap(out *ActionsJobLog, unranged, incomplete bool, completeEnd, total, streamLimit int64) {
	if !unranged || out.consumedThrough < streamLimit || !(incomplete || out.Truncated) {
		return
	}
	// Consuming exactly the cap without verifying EOF does not by itself
	// prove overflow. Allow a later bounded read from the last complete line.
	if out.consumedThrough == streamLimit && completeEnd < streamLimit && total <= streamLimit && !out.Truncated {
		return
	}
	out.Truncated = true
	if out.NextOffset >= streamLimit {
		out.NextOffset = -1
	}
	if out.ResumeOffset >= streamLimit {
		out.ResumeOffset = -1
	}
}

func readJobLogExcerpt(ctx context.Context, location *url.URL) (ActionsJobLog, error) {
	tailCtx, cancel := context.WithTimeout(ctx, jobLogTailLimit)
	defer cancel()
	response, start, rangeEnd, total, err := jobLogRange(tailCtx, location, "bytes=-"+strconv.Itoa(jobLogTailBytes+1))
	if err != nil {
		return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, err)
	}
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable { // an empty log
		response.Body.Close()
		return ActionsJobLog{NextOffset: -1, ResumeOffset: -1}, nil
	}
	explicitTailSize, sizeETag := total, jobLogStrongETag(response)
	if response.StatusCode == http.StatusOK && explicitTailSize < 0 {
		// Keep the original bounded-scan fallback open. Do not read the
		// probe response body or mistake it for log output.
		explicitTailSize, sizeETag = probeJobLogSize(tailCtx, location)
	}
	if response.StatusCode == http.StatusOK && explicitTailSize > jobLogTailBytes {
		// Storage ignored the suffix range; ask again for an absolute range
		// covering the final bytes, based on the known or probed size.
		response.Body.Close()
		response, start, rangeEnd, total, err = jobLogRange(tailCtx, location, "bytes="+strconv.FormatInt(explicitTailSize-jobLogTailBytes-1, 10)+"-"+strconv.FormatInt(explicitTailSize-1, 10))
		if err != nil {
			return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, err)
		}
		if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			response.Body.Close()
			if total == 0 {
				return ActionsJobLog{NextOffset: -1, ResumeOffset: -1}, nil
			}
			// The document changed after storage advertised its old size.
			// Do not treat a storage diagnostic body as log output.
			return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
		}
	}
	var body io.Reader = response.Body
	unframed := response.StatusCode == http.StatusOK && !jobLogHasFramedEOF(response)
	tailETag := jobLogStrongETag(response)
	var sized *jobLogProbeAccounting
	if response.StatusCode == http.StatusOK && !unframed && total < 0 && explicitTailSize >= 0 &&
		sizeETag != "" && sizeETag == tailETag {
		// Framing proves transfer completeness, not representation identity.
		// Carry the prior size only when both responses have the same strong validator.
		sized = &jobLogProbeAccounting{reader: body, expected: explicitTailSize}
		body = sized
	}
	if response.StatusCode == http.StatusOK {
		start = 0
	}
	skipFirst := start > 0
	if skipFirst && rangeEnd-start > jobLogTailBytes {
		// Reserve the extra byte solely for detecting the first complete
		// line. A narrower response offers no such boundary evidence.
		reader := bufio.NewReader(body)
		previous, readErr := reader.ReadByte()
		if readErr != nil {
			response.Body.Close()
			return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, providerTransportError(tailCtx, readErr, false))
		}
		body, start, skipFirst = reader, start+1, previous != '\n'
	}
	tail, tailEnd, err := scanJobLog(body, start, -1, skipFirst, unframed || response.StatusCode == http.StatusPartialContent && rangeEnd < total, false)
	response.Body.Close()
	if err != nil && tail.ScannedBytes == 0 {
		return readJobLogHeadAfterTailTimeout(ctx, tailCtx, location, providerTransportError(tailCtx, err, false))
	}
	// A clean framed EOF establishes size for this response directly. A
	// bounded or interrupted response may retain only a bound probe size.
	uncertainEOF := unframed
	if total < 0 && response.StatusCode == http.StatusOK && start == 0 &&
		err == nil && !tail.Truncated && !uncertainEOF {
		total = tailEnd
	} else {
		total = retainedJobLogProbeSize(total, tailEnd, sized)
	}
	total = jobLogExactByteTotal(total, tailEnd, err == nil && !tail.Truncated && !uncertainEOF)
	out := tail
	out.TotalBytes, out.ResumeOffset = total, -1
	if start == 0 {
		markUnresumableJobLogCap(&out, response.StatusCode == http.StatusOK, uncertainEOF || err != nil || tailEnd < total, tailEnd, total, jobLogStreamLimit)
		if (out.Truncated || uncertainEOF) && out.TotalLines == 0 {
			if uncertainEOF && err == nil && !out.Truncated {
				return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
			}
			return ActionsJobLog{}, providerError("provider_response_too_large", "A complete log line did not fit in the bounded excerpt read.", response.StatusCode, 0, false)
		}
		if (err != nil || out.Truncated || tailEnd < total || uncertainEOF) &&
			(response.StatusCode != http.StatusOK || !out.Truncated && tailEnd < jobLogStreamLimit) {
			out.ResumeOffset = tailEnd
		}
		return out, nil
	}
	// Without a strong validator the suffix cannot be joined to a new
	// request. Keep its excerpts but leave the missing prefix resumable.
	if tail.scanFrom > 0 && tailETag == "" {
		out.ResumeOffset, out.Truncated = 0, true
		return out, nil
	}
	// Scan the start of the log, up to the tail's first whole line, with the
	// time that is left, but only keep bytes of the same representation.
	head := ActionsJobLog{}
	headEnd := int64(0)
	if ctx.Err() == nil && tail.scanFrom > 0 {
		response, headStart, headRangeEnd, headTotal, rangeErr := jobLogRange(ctx, location, "bytes=0-"+strconv.FormatInt(tail.scanFrom-1, 10))
		if rangeErr == nil {
			if (total >= 0 && headTotal >= 0 && headTotal != total) || jobLogStrongETag(response) != tailETag {
				// Keep the tail's own evidence rather than blending two
				// unbound representations. Resume at the first missing byte.
				response.Body.Close()
				out.TotalBytes, out.ResumeOffset, out.Truncated = -1, 0, true
				return out, nil
			}
			if headStart == 0 && response.StatusCode != http.StatusRequestedRangeNotSatisfiable {
				cutLast := tail.scanFrom != total || headRangeEnd != total || headTotal != total
				head, headEnd = scanJobLogHead(response, tail.scanFrom, cutLast)
			}
			response.Body.Close()
		}
	}
	if headEnd < tail.scanFrom {
		if head.Truncated && head.TotalLines == 0 && out.TotalLines == 0 {
			return ActionsJobLog{}, providerError("provider_response_too_large", "A complete log line did not fit in the bounded excerpt read.", response.StatusCode, 0, false)
		}
		out.ResumeOffset = headEnd
	} else if err != nil || out.Truncated || tailEnd < total {
		out.ResumeOffset = tailEnd
	}
	if out.ResumeOffset < 0 && headEnd == tail.scanFrom {
		// The suffix can have fewer than a full tail, or no whole line
		// at all. A complete joined scan can fill it from the head.
		joined := append(head.Tail, tail.Tail...)
		out.Tail = joined[max(0, len(joined)-JobLogTailLines):]
	}
	out.TotalLines += head.TotalLines
	out.Failures += head.Failures
	out.ScannedBytes += head.ScannedBytes
	out.Truncated = out.Truncated || head.Truncated
	// Each range already retained its earliest and latest windows. Select
	// again over the combined candidates, keeping all that fit.
	windows := append(append([][]ActionsJobLogLine(nil), head.Excerpts...), tail.Excerpts...)
	availableMarks := append(append([]int64(nil), head.ExcerptFailureOffsets...), tail.ExcerptFailureOffsets...)
	marks := append(append([]int64(nil), head.MoreMarks...), tail.MoreMarks...)
	if len(windows) > JobLogFirstExcerpts+JobLogLastExcerpts {
		last := len(windows) - JobLogLastExcerpts
		marks = append(marks, availableMarks[JobLogFirstExcerpts:last]...)
		windows = append(windows[:JobLogFirstExcerpts], windows[last:]...)
		availableMarks = append(availableMarks[:JobLogFirstExcerpts], availableMarks[last:]...)
	}
	slices.Sort(marks)
	out.Excerpts = windows
	out.MoreMarks = marks[:min(len(marks), JobLogMaxMarks)]
	out.ExcerptFailureOffsets = availableMarks
	return out, nil
}

// readJobLogHeadAfterTailTimeout uses only the parent request's remaining
// time. The ordinary resume scanner still enforces the original byte cap.
func readJobLogHeadAfterTailTimeout(ctx, tailCtx context.Context, location *url.URL, tailErr error) (ActionsJobLog, error) {
	if tailCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		if head, err := readJobLogExcerptFrom(ctx, location, 0); err == nil && (head.TotalLines > 0 || head.confirmedEmpty) {
			return head, nil
		}
	}
	return ActionsJobLog{}, tailErr
}

// The HTTP client validates Content-Length and the terminal chunk or HTTP/2
// stream framing. A bare HTTP/1.x connection close proves none of those.
func jobLogHasFramedEOF(response *http.Response) bool {
	return response.ContentLength >= 0 || slices.Contains(response.TransferEncoding, "chunked") || response.ProtoMajor >= 2
}

// readJobLogExcerptFrom continues an excerpt scan from a resume offset to the
// end of the log, again stopping with a resume offset when time runs out.
func readJobLogExcerptFrom(ctx context.Context, location *url.URL, from int64) (ActionsJobLog, error) {
	return readJobLogExcerptFromWithLimit(ctx, location, from, jobLogStreamLimit)
}

func readJobLogExcerptFromWithLimit(ctx context.Context, location *url.URL, from, streamLimit int64) (ActionsJobLog, error) {
	// Request the preceding byte so a nonzero resume can distinguish a
	// whole line from a fragment without another round trip.
	readStart := max(from-1, 0)
	response, start, rangeEnd, total, err := jobLogRange(ctx, location, "bytes="+strconv.FormatInt(readStart, 10)+"-")
	if err != nil {
		return ActionsJobLog{}, err
	}
	defer response.Body.Close()
	return readJobLogExcerptResponse(ctx, response, start, rangeEnd, total, from, streamLimit)
}

func readJobLogExcerptResponse(ctx context.Context, response *http.Response, start, rangeEnd, total, from, streamLimit int64) (ActionsJobLog, error) {
	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return ActionsJobLog{TotalBytes: total, NextOffset: -1, ResumeOffset: -1, confirmedEmpty: total == 0}, nil
	}
	readStart := max(from-1, 0)
	unframed := response.StatusCode == http.StatusOK && !jobLogHasFramedEOF(response)
	var body io.Reader = response.Body
	scanLimit := streamLimit
	if response.StatusCode == http.StatusOK && from != 0 {
		// Storage may ignore Range after reporting an interrupted prefix.
		// Retry within the same absolute stream budget, including discarded
		// bytes and the byte reserved to detect an incomplete capped line.
		if from > scanLimit || from == scanLimit && (unframed || total > scanLimit) {
			return ActionsJobLog{}, providerError("provider_response_too_large", "A log resume offset exceeded the bounded unranged excerpt read.", response.StatusCode, 0, false)
		}
		if total >= 0 && from > total {
			return ActionsJobLog{TotalBytes: total, NextOffset: -1, ResumeOffset: -1, confirmedEmpty: total == 0}, nil
		}
		body = io.LimitReader(body, scanLimit+1)
		if skipped, err := io.CopyN(io.Discard, body, readStart); err != nil {
			if err == io.EOF && !unframed {
				return ActionsJobLog{TotalBytes: skipped, NextOffset: -1, ResumeOffset: -1, confirmedEmpty: skipped == 0}, nil
			}
			return ActionsJobLog{}, providerTransportError(ctx, err, false)
		}
		start = readStart
		scanLimit -= from
	}
	if start != readStart {
		return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
	}
	skipFirst := false
	if start < from {
		reader := bufio.NewReader(body)
		previous, err := reader.ReadByte()
		if err != nil {
			if response.StatusCode == http.StatusOK && err == io.EOF && !unframed {
				// The bounded discard consumed exactly the whole unranged log.
				// Its clean EOF establishes the size even without a reported length.
				return ActionsJobLog{TotalBytes: readStart, NextOffset: -1, ResumeOffset: -1}, nil
			}
			return ActionsJobLog{}, providerTransportError(ctx, err, false)
		}
		body, start, skipFirst = reader, from, previous != '\n'
	}
	out, end, err := scanJobLogWithLimit(body, start, -1, skipFirst, unframed || response.StatusCode == http.StatusPartialContent && rangeEnd < total, false, scanLimit)
	markUnresumableJobLogCap(&out, response.StatusCode == http.StatusOK, unframed || err != nil || end < total, end, total, streamLimit)
	if err != nil && out.ScannedBytes == 0 {
		return ActionsJobLog{}, providerTransportError(ctx, err, false)
	}
	out.ResumeOffset = -1
	// Only an independently framed full response can confirm empty here.
	out.confirmedEmpty = response.StatusCode == http.StatusOK && from == 0 &&
		!unframed && total <= 0 && end == 0 && err == nil && !out.Truncated
	out.TotalBytes = jobLogExactByteTotal(total, end, err == nil && !out.Truncated && !unframed)
	if err != nil || out.Truncated || unframed || total >= 0 && end < total {
		if end <= from {
			if unframed && err == nil && !out.Truncated {
				return ActionsJobLog{}, invalidResponse(false, response.StatusCode)
			}
			return ActionsJobLog{}, providerError("provider_response_too_large", "A complete log line did not fit in the bounded excerpt read.", response.StatusCode, 0, false)
		}
		if response.StatusCode != http.StatusOK || !out.Truncated && end < streamLimit {
			out.ResumeOffset = end
		}
	}
	return out, nil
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
