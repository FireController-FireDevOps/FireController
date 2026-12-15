package instancehealth_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestReportAcceptsOrdinaryEscapedDetailWithinDecodedLimit(t *testing.T) {
	f := setup(t)
	worker := f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Reporter"})
	detail := strings.Repeat("A < B && C > D; ", 120)
	report := map[string]string{"state": "open", "detail": detail}
	encoded, err := json.Marshal(report)
	if err != nil || len(encoded) <= 4096 || len(detail) > 2000 {
		t.Fatalf("ordinary escaped report fixture is outside the expected lengths: %d / %d (%v)", len(encoded), len(detail), err)
	}
	path := "/api/v1/projects/" + f.home + "/workers/" + worker + "/health-issues/controller_fault"
	if w := f.do(http.MethodPut, path, f.admin, worker, report); w.Code != http.StatusOK {
		t.Fatalf("report rejected: %d %s", w.Code, w.Body.String())
	}
}
