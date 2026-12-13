package instancehealth_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/instancehealth"
)

func TestHealthRosterDeliversUncleanRestartToEachOperator(t *testing.T) {
	f := setup(t)
	second := f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Second operator"})
	roster := []string{f.operator, second}
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home,
		"operators":                  roster,
	}); w.Code != http.StatusOK {
		t.Fatalf("replace roster: %d %s", w.Code, w.Body.String())
	}

	counts := map[string]int{}
	for _, worker := range roster {
		counts[worker] = len(pending(t, f.store, worker))
	}
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	if _, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootBackups); err != nil {
		t.Fatal(err)
	}
	successor, err := instancehealth.RecordBoot(t.Context(), f.store, now.Add(time.Minute), instancehealth.BootService)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := successor.ReportPrevious(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if issue := issues(t, f.store)["unclean_restart/open"]; issue.Occurrences != 1 {
		t.Fatalf("reporting an existing boot twice counted that predecessor %d times", issue.Occurrences)
	}
	for _, worker := range roster {
		notices := pending(t, f.store, worker)
		if len(notices) != counts[worker]+1 || !strings.Contains(notices[len(notices)-1], "unclean_restart") {
			t.Fatal("each configured operator needs exactly one restart notice")
		}
	}
}
