package instancehealth_test

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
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

	// Keep the restart notice count independent of host volume pressure.
	monitor := instancehealth.New(f.store, instancehealth.Config{DataDir: filepath.Join(f.dir, "unavailable-disk-sample"), Now: func() time.Time { return now.Add(time.Minute + 24*time.Hour - time.Nanosecond) }})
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

func TestHealthRosterSkipsRetiredOperatorAndDeliversToActiveOperator(t *testing.T) {
	f := setup(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + f.home
	retired := f.create(base+"/workers", map[string]any{"name": "Soon retired operator"})
	if w := f.do(http.MethodPut, base+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home,
		"operators":                  []string{retired, f.operator},
	}); w.Code != http.StatusOK {
		t.Fatalf("replace roster: status %d", w.Code)
	}
	if w := f.do(http.MethodPost, base+"/workers/"+retired+"/retire", f.admin, f.operator, struct{}{}); w.Code != http.StatusOK {
		t.Fatalf("retire operator: status %d", w.Code)
	}
	var retained int
	if err := f.store.DB().QueryRowContext(t.Context(),
		"SELECT count(*) FROM instance_operators WHERE project_id=? AND worker_id=?", f.home, retired).Scan(&retained); err != nil || retained != 1 {
		t.Fatalf("retirement did not leave the configured roster row: count=%d err=%v", retained, err)
	}
	activeBefore, retiredBefore := len(pending(t, f.store, f.operator)), len(pending(t, f.store, retired))
	report := base + "/workers/" + f.operator + "/health-issues/controller_fault"
	if w := f.do(http.MethodPut, report, f.admin, f.operator, map[string]string{
		"state": "open", "detail": "ordinary controller notice",
	}); w.Code != http.StatusOK {
		t.Fatalf("report: status %d", w.Code)
	}
	if got := len(pending(t, f.store, f.operator)); got != activeBefore+1 {
		t.Fatalf("active operator inbox: got %d, want %d", got, activeBefore+1)
	}
	if got := len(pending(t, f.store, retired)); got != retiredBefore {
		t.Fatalf("retired operator inbox: got %d, want unchanged %d", got, retiredBefore)
	}
}
