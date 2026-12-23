package opvars_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func quietEnd(t *testing.T, store *core.Store) time.Time {
	t.Helper()
	var end time.Time
	if err := store.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) (err error) {
		end, err = opvars.QuietEnd(ctx, tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return end
}

func TestQuietTimeEndsByItselfAndOutlivesARestart(t *testing.T) {
	f := setup(t)
	path := "/api/v1/projects/" + f.project + "/settings/" + settingsmodel.QuietUntil
	set := func(token string, value any, revision, code int) {
		t.Helper()
		expect(t, f.call(http.MethodPut, path, token, map[string]any{"scope": "instance", "value": value, "expected_revision": revision}), code)
	}
	if !quietEnd(t, f.store).IsZero() {
		t.Fatal("quiet before anyone asked")
	}
	set(f.admin, nil, 0, 200) // nothing to end
	for _, bad := range []string{"soon", "0s", "-1h", "73h", "2020-01-01T00:00:00Z", time.Now().Add(80 * time.Hour).UTC().Format(time.RFC3339)} {
		set(f.admin, bad, 0, 400)
	}
	set(f.manager, "8h", 0, 403)
	before := time.Now()
	set(f.admin, "8h", 0, 200)
	end := quietEnd(t, f.store)
	if off := end.Sub(before.Add(8 * time.Hour)); off < -2*time.Second || off > time.Minute {
		t.Fatalf("quiet ends at %v", end)
	}

	// The end is a stored time, so a restart in between neither ends nor extends it.
	var id int
	var name, file string
	if err := f.store.DB().QueryRow(`PRAGMA database_list`).Scan(&id, &name, &file); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := core.Open(t.Context(), filepath.Dir(file))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := quietEnd(t, reopened); !got.Equal(end) {
		t.Fatalf("after a restart quiet ends at %v, want %v", got, end)
	}
}

func TestQuietTimeIsSwitchedByThePersonWhoSeesPlatformFaults(t *testing.T) {
	f := setup(t)
	path := "/api/v1/projects/" + f.project + "/settings/"
	type browser struct {
		id     string
		cookie *http.Cookie
	}
	login := func(token, id string) browser {
		t.Helper()
		r := httptest.NewRequest("POST", "http://localhost/api/v1/projects/"+f.project+"/browser-session", nil)
		r.SetPathValue("project_id", f.project)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		_, cookie, err := f.store.CreateBrowserSessionWithProjectSwitching(r, id, true)
		if err != nil {
			t.Fatal(err)
		}
		return browser{id, cookie}
	}
	press := func(b browser, setting string, value any, revision, code int) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"scope": "instance", "value": value, "expected_revision": revision})
		r := httptest.NewRequest("PUT", "http://localhost"+path+setting, bytes.NewReader(body))
		r.Header.Set("X-FC-Browser-Session", b.id)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Content-Type", "application/json")
		f.keys++
		r.Header.Set("Idempotency-Key", "press-"+strings.Repeat("x", f.keys))
		r.AddCookie(b.cookie)
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		expect(t, w, code)
	}
	manager, writer := login(f.manager, strings.Repeat("a", 32)), login(f.writer, strings.Repeat("b", 32))
	press(manager, settingsmodel.QuietUntil, "8h", 0, 403) // no operations home yet
	home := func(project string) {
		t.Helper()
		if _, err := f.store.DB().Exec(`INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,?,'person','2026-12-22T00:00:00Z')
 ON CONFLICT(id) DO UPDATE SET operations_home_project_id=excluded.operations_home_project_id`, project); err != nil {
			t.Fatal(err)
		}
	}
	home(f.other)
	press(manager, settingsmodel.QuietUntil, "8h", 0, 403)
	home(f.project)
	press(writer, settingsmodel.QuietUntil, "8h", 0, 403)
	press(manager, settingsmodel.PagePictures, "on", 0, 403) // only this one setting
	press(manager, settingsmodel.QuietUntil, "8h", 0, 200)
	if !quietEnd(t, f.store).After(time.Now()) {
		t.Fatal("the press did not start quiet time")
	}
	press(manager, settingsmodel.QuietUntil, nil, 1, 200)
	if end := quietEnd(t, f.store); end.IsZero() || end.After(time.Now()) {
		t.Fatalf("ending it left %v", end)
	}
	press(manager, settingsmodel.QuietUntil, nil, 2, 200) // already over
}
