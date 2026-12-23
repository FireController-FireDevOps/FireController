package instancehealth_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Open mistakes log entries bring the coordinator one quiet reminder per
// interval, which goes away once every entry is closed.
func TestFrictionReviewReminder(t *testing.T) {
	f := setup(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	jobs.Register(f.mux, f.store)
	base := "/api/v1/projects/" + f.other
	author := f.create(base+"/workers", map[string]string{"name": "Author"})
	coordinator := f.create(base+"/workers", map[string]string{"name": "Coordinator"})
	start := time.Now().UTC()
	now := start
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now }})
	put := func(path string, body map[string]any) {
		t.Helper()
		if w := f.do(http.MethodPut, base+path, f.admin, "", body); w.Code != http.StatusOK {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	note := func(phase string) string {
		t.Helper()
		w := f.do(http.MethodPost, base+"/notes", f.admin, "", map[string]string{"worker_id": author, "job_id": "", "phase": phase, "kind": "reminder", "body": "The spawn default picked the wrong model."})
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		return out.ID
	}
	// check runs the monitor days after the start and returns the reminders
	// waiting in the coordinator's inbox. Messages carry the real clock, so new
	// ones are moved to the monitor's.
	check := func(days int) (waiting []string) {
		t.Helper()
		now = start.AddDate(0, 0, days).Add(time.Hour)
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`UPDATE inbox_messages SET created_at=? WHERE created_at<?`,
			now.Format(time.RFC3339Nano), start.Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		digest, err := inbox.ReadWakeDigest(t.Context(), f.store.DB(), f.other, coordinator, now, false)
		if err != nil {
			t.Fatal(err)
		}
		if digest.Pending > 0 {
			waiting = append(waiting, digest.Oldest.Preview)
		}
		if digest.Pending > 1 {
			t.Fatalf("%d reminders wait at once", digest.Pending)
		}
		if wake, err := inbox.ReadWakeDigest(t.Context(), f.store.DB(), f.other, coordinator, now, true); err != nil || wake.Pending != 0 {
			t.Fatalf("the reminder would wake the coordinator: %+v %v", wake, err)
		}
		return waiting
	}
	expect := func(step string, got []string, want string) {
		t.Helper()
		if want == "" && len(got) == 0 || want != "" && len(got) == 1 && strings.HasPrefix(got[0], want) {
			return
		}
		t.Fatalf("%s: reminders %q, want %q", step, got, want)
	}

	note("handoff")
	first := note(inbox.NoteFriction)
	expect("no coordinator", check(8), "")
	put("/roles/coordinator", map[string]any{"worker_id": coordinator, "expected_revision": 0})
	expect("a fresh entry", check(6), "")
	expect("a week old entry", check(7), "1 mistakes log entry is open")
	second := note(inbox.NoteFriction)
	expect("within the interval", check(13), "1 mistakes log entry is open")
	expect("the next week replaces it", check(14), "2 mistakes log entries are open")
	put("/settings/"+settingsmodel.FrictionDays, map[string]any{"scope": "project", "value": "3", "expected_revision": 0})
	var sent int
	expect("a shorter interval", check(17), "2 mistakes log entries are open")
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_branch_notices WHERE kind='friction_review'`).Scan(&sent); err != nil || sent != 3 {
		t.Fatalf("sent %d reminders: %v", sent, err)
	}
	put("/settings/"+settingsmodel.FrictionDays, map[string]any{"scope": "project", "value": "0", "expected_revision": 1})
	expect("turned off", check(30), "")
	put("/settings/"+settingsmodel.FrictionDays, map[string]any{"scope": "project", "value": "7", "expected_revision": 2})
	expect("turned on again", check(31), "2 mistakes log entries are open")
	for _, id := range []string{first, second} {
		if w := f.do(http.MethodPatch, base+"/notes/"+id, f.admin, "", map[string]any{"expected_revision": 1, "status": "consumed"}); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	expect("every entry closed", check(32), "")
}
