package instancehealth_test

import (
	"context"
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
	if issue := issues(t, f.store)["unclean_restart/open"]; issue.Occurrences != 1 || issue.NotifiedAt != "" {
		t.Fatalf("want one committed restart occurrence without a delivery marker: %+v", issue)
	}
	if w := f.do(http.MethodGet, "/api/v1/projects/"+f.home+"/health/issues", f.admin, "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "unclean_restart") {
		t.Fatal("recorded restart should be readable before the inbox worker starts")
	}
	for _, worker := range roster {
		if len(pending(t, f.store, worker)) != counts[worker] {
			t.Fatal("startup unexpectedly delivered an inbox notice")
		}
	}

	monitor := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now.Add(time.Minute) }})
	ctx, stop := context.WithCancel(t.Context())
	done := monitor.Run(ctx)
	t.Cleanup(func() { stop(); <-done })
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	limit := time.NewTimer(5 * time.Second)
	defer limit.Stop()
	for issues(t, f.store)["unclean_restart/open"].NotifiedAt == "" {
		select {
		case <-ticker.C:
		case <-limit.C:
			t.Fatal("asynchronous initial notice did not commit")
		}
	}
	stop()
	<-done
	if err := monitor.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, worker := range roster {
		notices := pending(t, f.store, worker)
		if len(notices) != counts[worker]+1 || !strings.Contains(notices[len(notices)-1], "unclean_restart") {
			t.Fatal("each configured operator needs exactly one restart notice")
		}
	}
}
