package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestFleetWakeReportCLISelectorsAndOfflineHelp(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want client.FleetWakeReportOptions
	}{
		{nil, client.FleetWakeReportOptions{}},
		{[]string{"--hours", "1"}, client.FleetWakeReportOptions{Hours: 1}},
		{[]string{"--hours=168", "--limit=100", "--worker", "worker-one"}, client.FleetWakeReportOptions{Hours: 168, Limit: 100, WorkerID: "worker-one"}},
	} {
		call, ok := parseInvocation(append([]string{"workers", "wake-report"}, tc.args...))
		if !ok || call.mutation != nil || call.ownerManagement != nil || call.fleetWakeReport == nil || *call.fleetWakeReport != tc.want {
			t.Fatal("read selector parsing", tc.args, call, ok, tc.want)
		}
	}
	for _, args := range [][]string{{"--hours", "0"}, {"--hours", "169"}, {"--hours", "1", "--hours", "2"}, {"--hours", "01"}, {"--limit", "0"}, {"--limit", "101"}, {"--limit", "1", "--limit", "2"}, {"--worker", ""}, {"--worker", "../foreign"}, {"--worker", "worker-one", "--worker", "worker-two"}, {"--key", "forbidden"}, {"--cursor", "forbidden"}, {"worker-one"}} {
		var out, diag bytes.Buffer
		if code := RunContext(t.Context(), append([]string{"--profiles-file", "/missing", "workers", "wake-report"}, args...), nil, &out, &diag); code != ExitUsage || out.Len() != 0 || !strings.Contains(diag.String(), "invalid_arguments") {
			t.Fatal("invalid wake report reached profiles", args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	if code := RunContext(t.Context(), []string{"--profiles-file", "/missing", "workers", "wake-report", "--help"}, nil, &out, &diag); code != 0 || diag.Len() != 0 || !strings.Contains(out.String(), "docs/worker-wake.md") || !strings.Contains(out.String(), "--worker") {
		t.Fatal(code, out.String(), diag.String())
	}
}
