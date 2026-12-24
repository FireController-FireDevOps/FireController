package instancehealth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

// Each CI pass opens one critical issue, even when its PR is no longer on the
// queue by the next check, and then clears.
func TestCIPassIsToldOnce(t *testing.T) {
	f := setup(t)
	f.route()
	now := time.Now().UTC()
	pass := func(pull int, at time.Time) {
		t.Helper()
		if _, err := f.store.DB().Exec(`INSERT INTO review_merge_ci_passes(project_id,pull_number,head_sha,reason,worker_id,actor_id,passed_at) VALUES(?,?,?,'Checks passed on GitHub.','lead','principal',?)`,
			f.other, pull, strings.Repeat("a", 40), at.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	pass(1, now.Add(-time.Minute))
	pass(2, now.Add(-48*time.Hour)) // Too old to tell about now.
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }})
	for _, state := range []string{"open", "resolved", "resolved"} {
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var count int
		var got, severity, subject string
		if err := f.store.DB().QueryRow(`SELECT count(*),max(state),max(severity),max(subject) FROM instance_health_issues WHERE kind='ci_read_passed'`).Scan(&count, &got, &severity, &subject); err != nil ||
			count != 1 || got != state || severity != "critical" || subject != f.other+"/1@aaaaaaaaaaaa" {
			t.Fatalf("%d %q %q %q, want one %s: %v", count, got, severity, subject, state, err)
		}
	}
}
