package reviewexec

import (
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestProjectActionsJobLogDoesNotPromotePrefixToTotal(t *testing.T) {
	request := &actionsDiagnosticRequest{jobID: 9, offset: 5}
	facts := reviewprovider.ActionsJobLog{JobID: 9, TotalBytes: 20, TotalBytesUnknown: true,
		TotalLines: 4, ScannedBytes: 20, PageSkippedBytes: 5, NextOffset: 11, ResumeOffset: -1,
		Page: []reviewprovider.ActionsJobLogLine{{Offset: 5, Text: "first"}}}
	out, err := projectActionsJobLog(request, facts)
	if err != nil || out.TotalBytes != nil || out.TotalLines != nil || out.FailureLines != nil ||
		out.ScannedBytes != 6 || out.ScannedLines != 1 || out.NextOffset == nil || *out.NextOffset != 11 {
		t.Fatalf("partial page: %+v, %v", out, err)
	}
	completeSize := int64(30)
	facts.StorageTotalBytes = &completeSize
	facts.TotalBytesUnknown = false
	out, err = projectActionsJobLog(request, facts)
	if err != nil || out.TotalBytes == nil || *out.TotalBytes != completeSize || out.TotalLines != nil {
		t.Fatalf("framed size: %+v, %v", out, err)
	}
}
