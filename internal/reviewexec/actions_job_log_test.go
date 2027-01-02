package reviewexec

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestProjectActionsJobLogTrimsEarliestExcerptsToTheAnswerBound(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: -1, binding: actionsDiagnosticBinding{project: "project_x", repository: "owner/repo", repositoryID: 1}}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 1 << 20, NextOffset: -1}
	for i := 0; i < 6; i++ {
		window := []reviewprovider.ActionsJobLogLine{}
		for j := 0; j < 80; j++ {
			window = append(window, reviewprovider.ActionsJobLogLine{Offset: int64(i*100000 + j*400), Text: strings.Repeat("y", 400), Failure: j == 25})
		}
		facts.Excerpts = append(facts.Excerpts, window)
	}
	facts.Tail = facts.Excerpts[5][:40]
	out, err := projectActionsJobLog(request, facts)
	var omitted []int64
	for i := range out.OmittedText {
		omitted = append(omitted, int64(i*100000+25*400))
	}
	raw, _ := json.Marshal(out)
	if err != nil || len(raw)+1 > ActionsJobLogBytes || out.OmittedText == 0 || len(out.Excerpts)+out.OmittedText != 6 || len(out.MoreFailures) != out.OmittedText || !slices.Equal(out.MoreFailures, omitted) || out.Tail == nil || out.Excerpts[len(out.Excerpts)-1].Offset != 500000 {
		t.Fatal(len(raw), out.OmittedText, out.MoreFailures, err)
	}
	if _, err := projectActionsJobLog(request, reviewprovider.ActionsJobLog{JobID: 8}); err == nil {
		t.Fatal("another job's log was accepted")
	}
}

func TestActionsJobLogWindowErrorIsTerminal(t *testing.T) {
	err := actionsDiagnosticProviderFailure(fmt.Errorf("reader: %w", reviewprovider.ErrJobLogLineExceedsPageWindow))
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Status != 422 || failure.Code != "actions_job_log_line_exceeds_page_window" || failure.Details != nil {
		t.Fatalf("unexpected public error: %#v", err)
	}
	if failure.Message != "The log line exceeds the bounded page read. Stop paging: no next offset is available, and this page does not establish what follows." {
		t.Fatalf("unexpected paging guidance: %q", failure.Message)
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

func TestProjectActionsJobLogPageFitsTheEncodedAnswer(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: 0}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 1 << 20, NextOffset: 32000, ResumeOffset: -1}
	for i := range 80 {
		facts.Page = append(facts.Page, reviewprovider.ActionsJobLogLine{Offset: int64(i * 400), Text: strings.Repeat("\x1b", 399)})
	}
	out, err := projectActionsJobLog(request, facts)
	raw, _ := json.Marshal(out)
	if err != nil || len(raw)+1 > ActionsJobLogBytes || out.Page == nil || out.NextOffset == nil {
		t.Fatalf("a colour-coded page must be shortened, not refused: %d bytes, %v", len(raw), err)
	}
	kept := strings.Count(out.Page.Text, "\n") + 1
	if kept >= 80 || *out.NextOffset != int64(kept*400) {
		t.Fatalf("kept %d lines but continue at %d", kept, *out.NextOffset)
	}
}
