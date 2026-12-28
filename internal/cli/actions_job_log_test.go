package cli

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestActionsJobLogCLIExactDecimalInvocation(t *testing.T) {
	call, ok := parseInvocation([]string{"reviews", "actions-job-log", "--job", "9007199254740993", "--offset=0"})
	if !ok || call.actionsJobLog == nil || call.actionsJobLog.JobID != 9007199254740993 || call.actionsJobLog.Offset == nil || *call.actionsJobLog.Offset != 0 {
		t.Fatalf("job log lookup did not retain exact selection: %+v", call.actionsJobLog)
	}
	for _, flags := range [][]string{{"--job", "1.0"}, {"--job=9223372036854775808"}, {"--job=7", "--offset=0", "--scan-from=0"}, {"--job=7", "--job=8"}} {
		if _, ok := parseInvocation(append([]string{"reviews", "actions-job-log"}, flags...)); ok {
			t.Fatalf("invalid flags accepted: %v", flags)
		}
	}
	var out bytes.Buffer
	if emitOperationHelp("actions-job-log", &out, io.Discard) != ExitSuccess || !strings.Contains(out.String(), "reviews actions-job-log") {
		t.Fatal("read-only command absent from discovery")
	}
}
