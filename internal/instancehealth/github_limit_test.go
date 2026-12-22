package instancehealth

import (
	"strings"
	"testing"
	"time"
)

// 22 Dec 2026: the controller ran out of GitHub requests at 02:46Z with no
// alert. One warning opens while the limit lasts and clears by itself after.
func TestGitHubLimitWarnsUntilTheReset(t *testing.T) {
	since := time.Date(2026, 12, 22, 2, 46, 0, 0, time.UTC)
	until := time.Date(2026, 12, 22, 3, 7, 0, 0, time.UTC)
	limit := func(now time.Time) (time.Time, time.Time, bool) {
		return since, until, now.Before(until)
	}
	f := githubLimit(since.Add(time.Minute), limit)
	if !f.ok || len(f.problems) != 1 || !f.resolveOnly[githubLimitSubject] || len(f.resolveOnly) != 1 {
		t.Fatalf("limited: %+v", f)
	}
	o := f.problems[0]
	if o.kind != "overload" || o.subject != githubLimitSubject || o.severity != "warning" || o.recipient != "" ||
		!strings.Contains(o.detail, "ran out at 02:46 UTC") || !strings.Contains(o.detail, "resume at 03:07 UTC") || len(o.detail) > 400 {
		t.Fatalf("observation %+v", o)
	}
	if f := githubLimit(until, limit); !f.ok || len(f.problems) != 0 || !f.resolveOnly[githubLimitSubject] {
		t.Fatalf("after the reset the issue must clear: %+v", f)
	}
}
