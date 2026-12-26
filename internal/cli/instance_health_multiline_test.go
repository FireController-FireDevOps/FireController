package cli

import "testing"

func TestHealthReportKeepsMultilineDetail(t *testing.T) {
	const detail = "Review import needs attention\nThe retained result is incomplete."
	got, ok := parseHealth("report", []string{"controller_fault", "--state", "open", "--key", "health-report-multiline", "--detail", detail})
	if !ok || got.detail != detail {
		t.Fatalf("parseHealth got (%+v, %t), want unchanged multiline detail", got, ok)
	}
}
