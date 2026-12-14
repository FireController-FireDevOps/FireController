package reviewexec

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/benhook1013/FireController/internal/reviewprovider"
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
	}
	facts.Tail = facts.Excerpts[5][:40]
	out, err := projectActionsJobLog(request, facts)
	raw, _ := json.Marshal(out)
	if err != nil || len(raw)+1 > ActionsJobLogBytes || out.OmittedText == 0 || len(out.Excerpts)+out.OmittedText != 6 || out.MoreFailures[0] != int64((out.OmittedText-1)*100000) || out.Tail == nil || out.Excerpts[len(out.Excerpts)-1].Offset != 500000 {
		t.Fatal(len(raw), out.OmittedText, out.MoreFailures, err)
	}
	if _, err := projectActionsJobLog(request, reviewprovider.ActionsJobLog{JobID: 8}); err == nil {
		t.Fatal("another job's log was accepted")
	}
}

func TestProjectActionsJobLogFitsEncodedPageAtWholeLineBoundary(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: 7, binding: actionsDiagnosticBinding{
		project: "project_x", repository: "owner/repo", repositoryID: 1,
	}}
	var rawLines []reviewprovider.ActionsJobLogLine
	var texts []string
	for i := range 70 {
		txt := strings.Repeat("<", reviewprovider.JobLogLineBytes-3) + fmt.Sprintf("%03d", i)
		texts = append(texts, txt)
		rawLines = append(rawLines, reviewprovider.ActionsJobLogLine{Offset: int64(7 + i*401), Text: txt})
	}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 100000, Page: rawLines, NextOffset: 35000}
	first, err := projectActionsJobLog(request, facts)
	encoded, _ := json.Marshal(first)
	if err != nil || first.Page == nil || first.NextOffset == nil || len(encoded)+1 > ActionsJobLogBytes {
		t.Fatalf("encoded=%d page=%v next=%v err=%v", len(encoded), first.Page != nil, first.NextOffset, err)
	}
	count := len(strings.Split(first.Page.Text, "\n"))
	if count < 1 || count >= len(rawLines) || *first.NextOffset != rawLines[count].Offset || first.Page.Offset != request.offset {
		t.Fatalf("page line count=%d next=%d", count, *first.NextOffset)
	}
	request.offset = *first.NextOffset
	facts.Page = rawLines[count:]
	second, err := projectActionsJobLog(request, facts)
	encoded, _ = json.Marshal(second)
	if err != nil || second.Page == nil || second.NextOffset == nil || *second.NextOffset != facts.NextOffset ||
		len(encoded)+1 > ActionsJobLogBytes || second.Page.Offset != request.offset ||
		first.Page.Text+"\n"+second.Page.Text != strings.Join(texts, "\n") {
		t.Fatalf("second page did not continue exactly: encoded=%d next=%v err=%v", len(encoded), second.NextOffset, err)
	}
}
