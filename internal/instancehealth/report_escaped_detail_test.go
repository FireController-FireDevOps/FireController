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

func TestReportRejectsReferencesThatWouldBeTruncated(t *testing.T) {
	f := setup(t)
	worker := f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Reporter"})
	path := "/api/v1/projects/" + f.home + "/workers/" + worker + "/health-issues/controller_fault"
	suffix := "_" + strings.Repeat("1", 32)
	ref := strings.Repeat("a", 160-len(f.home)-len(worker)-2-len(suffix)) + suffix
	report := map[string]string{"state": "open", "reference": ref}
	if w := f.do(http.MethodPut, path, f.admin, worker, report); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, state := range []string{"open", "resolved"} {
		report["reference"], report["state"] = "a"+ref, state
		w := f.do(http.MethodPut, path, f.admin, worker, report)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "validation_failed") || !strings.Contains(w.Body.String(), "160") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	report["reference"] = ref
	if w := f.do(http.MethodPut, path, f.admin, worker, report); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"resolved"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
