package cli

import "testing"

func TestHealthReportKeepsMultilineDetail(t *testing.T) {
	const detail = "Review import needs attention\nThe retained result is incomplete."
	for _, flags := range [][]string{{"--detail", detail}, {"--detail=" + detail}} {
		args := append([]string{"controller_fault", "--state", "open", "--key", "health-report-multiline"}, flags...)
		got, ok := parseHealth("report", args)
		if !ok || got.detail != detail {
			t.Fatalf("parseHealth got (%+v, %t), want unchanged multiline detail", got, ok)
		}
	}
}
