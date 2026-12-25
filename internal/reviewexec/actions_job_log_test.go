package reviewexec

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestProjectActionsJobLogTrimsEarliestExcerptsToTheAnswerBound(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: -1, binding: actionsDiagnosticBinding{project: "project_x", repository: "owner/repo", repositoryID: 1}}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 1 << 20, NextOffset: -1}
	for i := 0; i < 6; i++ {
		window := []reviewprovider.ActionsJobLogLine{}
		for j := 0; j < 80; j++ {
			window = append(window, reviewprovider.ActionsJobLogLine{Offset: int64(i*100000 + j*400), Text: strings.Repeat("y", 400)})
		}
		facts.Excerpts = append(facts.Excerpts, window)
		facts.ExcerptFailureOffsets = append(facts.ExcerptFailureOffsets, window[25].Offset)
	}
	facts.Tail = facts.Excerpts[5][:40]
	out, err := projectActionsJobLog(request, facts)
	raw, _ := json.Marshal(out)
	if err != nil || len(raw)+1 > ActionsJobLogBytes || out.OmittedText == 0 || len(out.Excerpts)+out.OmittedText != 6 || len(out.MoreFailures) != out.OmittedText || out.Tail == nil || out.Excerpts[len(out.Excerpts)-1].Offset != 500000 {
		t.Fatal(len(raw), out.OmittedText, out.MoreFailures, err)
	}
	wantOffsets := slices.Clone(facts.ExcerptFailureOffsets[:out.OmittedText])
	gotOffsets := out.MoreFailures
	if !slices.Equal(gotOffsets, wantOffsets) {
		t.Fatalf("omitted offsets = %v, want %v", gotOffsets, wantOffsets)
	}

	if _, err := projectActionsJobLog(request, reviewprovider.ActionsJobLog{JobID: 8}); err == nil {
		t.Fatal("another job's log was accepted")
	}
}

func TestProjectActionsJobLogFitsEncodedPageAtWholeLineBoundary(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: 3, binding: actionsDiagnosticBinding{
		project: "project_x", repository: "owner/repo", repositoryID: 1,
	}}
	var rawLines []reviewprovider.ActionsJobLogLine
	var texts []string
	for i := range 70 {
		txt := strings.Repeat("<", reviewprovider.JobLogLineBytes-3) + fmt.Sprintf("%03d", i)
		texts = append(texts, txt)
		rawLines = append(rawLines, reviewprovider.ActionsJobLogLine{Offset: int64(7 + i*401), Text: txt})
	}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 100000, TotalLines: int64(len(rawLines)), ScannedBytes: int64(len(rawLines) * 401), Page: rawLines, NextOffset: 7 + int64(len(rawLines)*401)}
	first, err := projectActionsJobLog(request, facts)
	encoded, _ := json.Marshal(first)
	if err != nil || first.Page == nil || first.NextOffset == nil || len(encoded)+1 > ActionsJobLogBytes {
		t.Fatalf("encoded=%d page=%v next=%v err=%v", len(encoded), first.Page != nil, first.NextOffset, err)
	}
	count := len(strings.Split(first.Page.Text, "\n"))
	if count < 1 || count >= len(rawLines) || *first.NextOffset != rawLines[count].Offset || first.Page.Offset != rawLines[0].Offset {
		t.Fatalf("page line count=%d next=%d", count, *first.NextOffset)
	}
	if first.ScannedLines != int64(count) || first.ScannedBytes != *first.NextOffset-rawLines[0].Offset ||
		first.TotalBytes == nil || *first.TotalBytes != facts.TotalBytes || first.TotalLines != nil {
		t.Fatalf("shortened page coverage lines=%d bytes=%d", first.ScannedLines, first.ScannedBytes)
	}
	request.offset = *first.NextOffset
	facts.Page = rawLines[count:]
	facts.TotalLines = int64(len(facts.Page))
	facts.ScannedBytes = facts.NextOffset - request.offset
	second, err := projectActionsJobLog(request, facts)
	encoded, _ = json.Marshal(second)
	if err != nil || second.Page == nil || second.NextOffset == nil || *second.NextOffset != facts.NextOffset ||
		len(encoded)+1 > ActionsJobLogBytes || second.Page.Offset != request.offset ||
		second.ScannedLines != facts.TotalLines || second.ScannedBytes != facts.ScannedBytes ||
		first.Page.Text+"\n"+second.Page.Text != strings.Join(texts, "\n") {
		t.Fatalf("second page did not continue exactly: encoded=%d next=%v err=%v", len(encoded), second.NextOffset, err)
	}
}

func TestProjectActionsJobLogSeparatesScannedAndExactTotals(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: 0}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: -1, TotalLines: 2, ScannedBytes: 20, NextOffset: 20, ResumeOffset: -1,
		Page: []reviewprovider.ActionsJobLogLine{{Offset: 0, Text: "alpha"}, {Offset: 10, Text: "beta"}}}
	for _, tc := range []struct {
		total                        int64
		wantByteTotal, wantLineTotal bool
	}{
		{-1, false, false},
		{30, true, false},
		{20, true, true},
	} {
		facts.TotalBytes = tc.total
		if tc.wantLineTotal {
			facts.NextOffset = -1
		}
		got, err := projectActionsJobLog(request, facts)
		b, _ := json.Marshal(got)
		var wire map[string]json.RawMessage
		_ = json.Unmarshal(b, &wire)
		_, hasByteTotal := wire["total_bytes"]
		_, hasLineTotal := wire["total_lines"]
		if err != nil || hasByteTotal != tc.wantByteTotal || hasLineTotal != tc.wantLineTotal ||
			(tc.wantLineTotal && string(wire["total_lines"]) != "2") ||
			string(wire["scanned_lines"]) != "2" || (got.NextOffset != nil) != (facts.NextOffset >= 0) || got.Page == nil {
			t.Fatalf("total=%d result=%s err=%v", tc.total, b, err)
		}
	}
}

func TestProjectActionsJobLogDoesNotTreatContinuationAsComplete(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: -1}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 20, ScannedBytes: 20, TotalLines: 2, NextOffset: -1, ResumeOffset: 20}
	got, err := projectActionsJobLog(request, facts)
	if err != nil || got.TotalBytes == nil || *got.TotalBytes != 20 || got.TotalLines != nil ||
		got.ScannedLines != 2 || got.ResumeOffset == nil || *got.ResumeOffset != 20 {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestProjectActionsJobLogPageCoverageExcludesSkippedPrefix(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: 4}
	facts := reviewprovider.ActionsJobLog{
		JobID: 9, TotalBytes: 14, TotalLines: 3, ScannedBytes: 14, PageSkippedBytes: 4,
		NextOffset: -1, ResumeOffset: -1, Page: []reviewprovider.ActionsJobLogLine{
			{Offset: 4, Text: "two"}, {Offset: 8, Text: "three"},
		},
	}
	got, err := projectActionsJobLog(request, facts)
	if err != nil || got.ScannedBytes != 10 || got.ScannedLines != 2 || got.TotalBytes == nil ||
		*got.TotalBytes != 14 || got.TotalLines == nil || *got.TotalLines != 3 {
		t.Fatalf("page coverage or proved whole-log totals changed: %+v, %v", got, err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), `"failure_lines"`) {
		t.Fatal("page reported a count it did not compute")
	}
	request.offset = -1
	got, err = projectActionsJobLog(request, facts)
	raw, _ = json.Marshal(got)
	if err != nil || !strings.Contains(string(raw), `"failure_lines":0`) {
		t.Fatalf("excerpt did not report an explicit zero: %s, %v", raw, err)
	}
}

func TestProjectActionsJobLogFitsMaximumTailWithoutReducingIt(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: -1, binding: actionsDiagnosticBinding{
		project: "project_0123456789abcdef0123456789abcdef", repository: strings.Repeat("a", 39) + "/" + strings.Repeat("b", 100), repositoryID: 1,
	}}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 80000, NextOffset: -1, ResumeOffset: -1}
	for i := range reviewprovider.JobLogMaxMarks {
		facts.MoreMarks = append(facts.MoreMarks, int64(i*500))
	}
	for i := range reviewprovider.JobLogTailLines {
		facts.Tail = append(facts.Tail, reviewprovider.ActionsJobLogLine{Offset: int64(40000 + i*500), Text: strings.Repeat("<", reviewprovider.JobLogLineBytes) + "."})
	}
	out, err := projectActionsJobLog(request, facts)
	raw, marshalErr := json.Marshal(out)
	if err != nil || marshalErr != nil || len(raw)+1 > ActionsJobLogBytes || out.Tail == nil || strings.Count(out.Tail.Text, "\n") != reviewprovider.JobLogTailLines-1 {
		t.Fatalf("96 KiB budget cannot fit maximum provider tail: %d bytes, projection=%v, marshal=%v", len(raw)+1, err, marshalErr)
	}
}
