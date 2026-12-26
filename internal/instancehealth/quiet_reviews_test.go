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
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// reminders runs the monitor on its own clock and reads what waits in the
// coordinator's inbox.
type reminders struct {
	*fixture
	base, author, coordinator string
	monitor                   *instancehealth.Monitor
	start, now                time.Time
}

func newReminders(t *testing.T) *reminders {
	t.Helper()
	f := setup(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := projectmap.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	jobs.Register(f.mux, f.store)
	projectmap.Register(f.mux, f.store, nil)
	r := &reminders{fixture: f, base: "/api/v1/projects/" + f.other, start: time.Now().UTC()}
	r.now = r.start
	r.author = f.create(r.base+"/workers", map[string]string{"name": "Author"})
	r.coordinator = f.create(r.base+"/workers", map[string]string{"name": "Coordinator"})
	r.monitor = instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return r.now }})
	return r
}

func (r *reminders) put(t *testing.T, path string, body map[string]any) {
	t.Helper()
	if w := r.do(http.MethodPut, r.base+path, r.admin, "", body); w.Code != http.StatusOK {
		t.Fatal(path, w.Code, w.Body.String())
	}
}

// expect checks days after the start that one reminder waits, or none. Messages
// carry the real clock, so new ones are moved to the monitor's.
func (r *reminders) expect(t *testing.T, step string, days int, want string) {
	t.Helper()
	r.now = r.start.AddDate(0, 0, days).Add(time.Hour)
	if err := r.monitor.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.DB().Exec(`UPDATE inbox_messages SET created_at=? WHERE created_at<?`,
		r.now.Format(time.RFC3339Nano), r.start.Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	digest, err := inbox.ReadWakeDigest(t.Context(), r.store.DB(), r.other, r.coordinator, r.now, false)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" && digest.Pending != 0 || want != "" && (digest.Pending != 1 || !strings.HasPrefix(digest.Oldest.Preview, want)) {
		t.Fatalf("%s: %d reminders wait, the oldest %q, want %q", step, digest.Pending, digest.Oldest.Preview, want)
	}
	if wake, err := inbox.ReadWakeDigest(t.Context(), r.store.DB(), r.other, r.coordinator, r.now, true); err != nil || wake.Pending != 0 {
		t.Fatalf("the reminder would wake the coordinator: %+v %v", wake, err)
	}
}

// The handwritten top of the Project page brings a reminder once nobody has
// touched it for a while, and an update answers it.
func TestProjectReviewReminder(t *testing.T) {
	f := newReminders(t)
	f.put(t, "/roles/coordinator", map[string]any{"worker_id": f.coordinator, "expected_revision": 0})
	entry := func(placement string) string {
		t.Helper()
		w := f.do(http.MethodPost, f.base+"/map/entries", f.admin, "", map[string]string{"kind": "workstream", "title": "Entry", "placement": placement})
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		return out.ID
	}
	entry("")
	f.expect(t, "nothing on the page is handwritten", 20, "")
	goal := entry("goal")
	f.expect(t, "two weeks haven't passed", 13, "")
	f.expect(t, "two weeks have passed", 14, "The top of the Project page was last updated on ")
	f.expect(t, "one reminder is enough", 27, "The top of the Project page was last updated on ")
	// An update made on day 27 answers the reminder.
	updated := f.start.AddDate(0, 0, 27).Add(2 * time.Hour).Format("2006-01-02T15:04:05.000000000Z")
	if _, err := f.store.DB().Exec(`UPDATE project_map_entries SET state_json=json_set(state_json,'$.updated_at',?) WHERE id=?`, updated, goal); err != nil {
		t.Fatal(err)
	}
	f.expect(t, "the page was updated", 28, "")
	f.expect(t, "two weeks after the update", 42, "The top of the Project page was last updated on ")
	f.put(t, "/settings/"+settingsmodel.ProjectReviewDays, map[string]any{"scope": "project", "value": "0", "expected_revision": 0})
	f.expect(t, "turned off", 60, "")
}

// Open mistakes log entries bring the coordinator one quiet reminder per
// interval, which goes away once every entry is closed.
func TestFrictionReviewReminder(t *testing.T) {
	f := newReminders(t)
	note := func(phase string) string {
		t.Helper()
		w := f.do(http.MethodPost, f.base+"/notes", f.admin, "", map[string]string{"worker_id": f.author, "job_id": "", "phase": phase, "kind": "reminder", "body": "The spawn default picked the wrong model."})
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == "" {
			t.Fatal(w.Code, w.Body.String())
		}
		return out.ID
	}
	note("handoff")
	first := note(inbox.NoteFriction)
	f.expect(t, "no coordinator", 8, "")
	f.put(t, "/roles/coordinator", map[string]any{"worker_id": f.coordinator, "expected_revision": 0})
	f.expect(t, "a fresh entry", 6, "")
	f.expect(t, "a week old entry", 7, "1 mistakes log entry is open")
	second := note(inbox.NoteFriction)
	f.expect(t, "within the interval", 13, "1 mistakes log entry is open")
	f.expect(t, "the next week replaces it", 14, "2 mistakes log entries are open")
	f.put(t, "/settings/"+settingsmodel.FrictionDays, map[string]any{"scope": "project", "value": "3", "expected_revision": 0})
	var sent int
	f.expect(t, "a shorter interval", 17, "2 mistakes log entries are open")
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_branch_notices WHERE kind='friction_review'`).Scan(&sent); err != nil || sent != 3 {
		t.Fatalf("sent %d reminders: %v", sent, err)
	}
	f.put(t, "/settings/"+settingsmodel.FrictionDays, map[string]any{"scope": "project", "value": "0", "expected_revision": 1})
	f.expect(t, "turned off", 30, "")
	f.put(t, "/settings/"+settingsmodel.FrictionDays, map[string]any{"scope": "project", "value": "7", "expected_revision": 2})
	f.expect(t, "turned on again", 31, "2 mistakes log entries are open")
	for _, id := range []string{first, second} {
		if w := f.do(http.MethodPatch, f.base+"/notes/"+id, f.admin, "", map[string]any{"expected_revision": 1, "status": "consumed"}); w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	f.expect(t, "every entry closed", 32, "")
}
