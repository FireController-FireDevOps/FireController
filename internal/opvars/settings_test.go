package opvars_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestRoutineWakeIntervalIsBoundToAnActiveWorker(t *testing.T) {
	f := setup(t)
	worker, second := core.NewID("worker"), core.NewID("worker")
	for _, id := range []string{worker, second} {
		if _, err := f.store.DB().ExecContext(t.Context(), "INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, id, id); err != nil {
			t.Fatal(err)
		}
	}
	path := func(project, id string) string {
		return "/api/v1/projects/" + project + "/settings/" + settingsmodel.RoutineWakeIntervalPrefix + id
	}
	read := func(id, want string, rev int64) {
		t.Helper()
		w := f.call(http.MethodGet, path(f.project, id), f.reader, nil)
		expect(t, w, 200)
		var detail settingsmodel.Detail
		decode(t, w, &detail)
		if detail.Value != want || detail.Project.Revision != rev || detail.Descriptor.WorkerID != id {
			t.Fatal(detail)
		}
	}
	set := func(project, token, scope, value string, rev int, status int) {
		t.Helper()
		expect(t, f.call(http.MethodPut, path(project, worker), token, map[string]any{"scope": scope, "value": value, "expected_revision": rev}), status)
	}
	read(worker, "900", 0)
	for _, invalid := range []string{"-1", "86401", "01", "1.5", "off"} {
		set(f.project, f.manager, "project", invalid, 0, 400)
	}
	set(f.project, f.admin, "instance", "600", 0, 400)
	set(f.project, f.writer, "project", "600", 0, 403)
	set(f.other, f.admin, "project", "600", 0, 404)
	set(f.project, f.manager, "project", "86400", 0, 200)
	set(f.project, f.manager, "project", "0", 0, 409)
	read(worker, "86400", 1)
	set(f.project, f.manager, "project", "0", 1, 200)
	read(worker, "0", 2)
	read(second, "900", 0)
	expect(t, f.call(http.MethodGet, path(f.other, worker), f.outside, nil), 404)
}

func TestAutoRestackSettingScopesValidationAndReplay(t *testing.T) {
	f := setup(t)
	key := settingsmodel.AutoRestack
	path := "/api/v1/projects/" + f.project + "/settings/"
	set := func(token, selected, scope, value string, rev any) *httptest.ResponseRecorder {
		return f.call(http.MethodPut, path+selected, token, map[string]any{"scope": scope, "value": value, "expected_revision": rev})
	}
	read := func(project string) settingsmodel.Detail {
		w := f.call(http.MethodGet, "/api/v1/projects/"+project+"/settings/"+key, f.admin, nil)
		expect(t, w, 200)
		var out settingsmodel.Detail
		decode(t, w, &out)
		return out
	}
	if got := read(f.project); got.Value != "off" || got.Scope != "default" || got.Instance.Revision != 0 || got.Project.Revision != 0 {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		name, token, selected, scope, value string
		rev                                 any
		code                                int
		errorCode                           string
	}{
		{"unknown", f.admin, "settings.review.unknown", "project", "on", 0, 400, "unknown_setting"},
		{"value", f.admin, key, "project", "ON", 0, 400, "validation_failed"},
		{"scope", f.admin, key, "worker", "on", 0, 400, "validation_failed"},
		{"revision", f.admin, key, "project", "on", nil, 400, "validation_failed"},
		{"project writer", f.writer, key, "project", "on", 0, 403, "forbidden"},
		{"project manager instance write", f.manager, key, "instance", "on", 0, 403, "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := set(tc.token, tc.selected, tc.scope, tc.value, tc.rev)
			if got.Code != tc.code || !strings.Contains(got.Body.String(), tc.errorCode) {
				t.Fatalf("status %d: %s", got.Code, got.Body.String())
			}
		})
	}
	initial := set(f.manager, key, "project", "on", 0)
	f.keys--
	replayed := set(f.manager, key, "project", "on", 0)
	if initial.Code != 200 || initial.Body.String() != replayed.Body.String() || replayed.Code != 200 || !strings.Contains(initial.Body.String(), `"revision":1`) {
		t.Fatalf("initial %+v, replay %+v", initial, replayed)
	}
	if got := read(f.project); got.Value != "on" || got.Scope != "project" || got.Project.Revision != 1 {
		t.Fatal(got)
	}
	if got := read(f.other); got.Value != "off" || got.Scope != "default" {
		t.Fatal("project setting crossed project boundary", got)
	}
	if got := set(f.admin, key, "instance", "off", 0); got.Code != 200 {
		t.Fatal(got)
	}
	if got := read(f.project); got.Value != "off" || got.Scope != "instance" || !got.Vetoed || got.Project.Value != "on" {
		t.Fatal("project on overrode the safety stop", got)
	}
	if got := set(f.manager, key, "project", "off", 0); got.Code != 409 || !strings.Contains(got.Body.String(), `"current_revision":1`) || !strings.Contains(got.Body.String(), "setting_revision_conflict") {
		t.Fatal("stale set did not return the current revision", got)
	}
	// A pre-existing opaque value that happens to match the public key
	// must never be interpreted as a typed setting.
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO operator_variable_history
 (project_id,key,revision,value,actor_id,created_at) VALUES(?,?,1,'on','old-operator','2026-12-12T00:00:00Z')`, f.other, key); err != nil {
		t.Fatal(err)
	}
	collision := f.call(http.MethodGet, "/api/v1/projects/"+f.other+"/settings/"+key, f.outside, nil)
	expect(t, collision, 409)
	if !strings.Contains(collision.Body.String(), "setting_key_collision") {
		t.Fatal(collision.Body.String())
	}
}

func TestDispatchSettingsCatalogResetAndHistory(t *testing.T) {
	f := setup(t)
	root := "/api/v1/projects/" + f.project + "/settings"
	catalog := f.call(http.MethodGet, root, f.reader, nil)
	expect(t, catalog, 200)
	var listed settingsmodel.Catalog
	decode(t, catalog, &listed)
	if len(listed.Settings) != len(settingsmodel.Settings()) || len(listed.Settings) != 52 {
		t.Fatal(listed)
	}
	for _, key := range []string{settingsmodel.HostedDispatch, settingsmodel.CLIDispatch, settingsmodel.SummaryPosts, settingsmodel.BaseRepair} {
		t.Run(key, func(t *testing.T) {
			path := root + "/" + key
			write := func(token, scope string, value any, revision int) *httptest.ResponseRecorder {
				t.Helper()
				return f.call(http.MethodPut, path, token, map[string]any{"scope": scope, "value": value, "expected_revision": revision})
			}
			read := func() settingsmodel.Detail {
				t.Helper()
				var detail settingsmodel.Detail
				w := f.call(http.MethodGet, path, f.reader, nil)
				expect(t, w, 200)
				decode(t, w, &detail)
				return detail
			}
			if got := read(); got.Value != "on" || got.Scope != "default" {
				t.Fatal(got)
			}
			expect(t, write(f.manager, "instance", "hold", 0), 403)
			expect(t, write(f.manager, "project", "off", 0), 400)
			expect(t, write(f.manager, "project", "on", 0), 200)
			expect(t, write(f.admin, "instance", "hold", 0), 200)
			if got := read(); got.Value != "hold" || got.Scope != "instance" || !got.Vetoed {
				t.Fatal(got)
			}
			expect(t, write(f.admin, "instance", nil, 0), 409)
			reset := write(f.admin, "instance", nil, 1)
			expect(t, reset, 200)
			f.keys--
			replay := write(f.admin, "instance", nil, 1)
			if replay.Code != 200 || replay.Body.String() != reset.Body.String() {
				t.Fatal("reset receipt changed", reset, replay)
			}
			if got := read(); got.Value != "on" || got.Scope != "project" || got.Instance.Revision != 2 || got.Instance.Value != "" {
				t.Fatal(got)
			}
			var first, second opvars.Page
			history := f.call(http.MethodGet, path+"/history?scope=instance&limit=1", f.reader, nil)
			expect(t, history, 200)
			decode(t, history, &first)
			if len(first.Items) != 1 || !first.HasMore || first.Cursor == "" || first.Items[0].Set || first.Items[0].Revision != 2 {
				t.Fatal(first)
			}
			history = f.call(http.MethodGet, path+"/history?scope=instance&limit=1&cursor="+first.Cursor, f.reader, nil)
			expect(t, history, 200)
			decode(t, history, &second)
			if len(second.Items) != 1 || second.HasMore || !second.Items[0].Set || second.Items[0].Value != "hold" ||
				second.Items[0].Revision != 1 || second.Items[0].ActorID == "" || second.Items[0].CreatedAt == "" {
				t.Fatal(second)
			}
		})
	}
}

func TestProjectWriterChangesEverydayReviewSettings(t *testing.T) {
	f := setup(t)
	root := "/api/v1/projects/" + f.project + "/settings/"
	set := func(key, token, scope string, value any, rev, status int) {
		t.Helper()
		expect(t, f.call(http.MethodPut, root+key, token, map[string]any{"scope": scope, "value": value, "expected_revision": rev}), status)
	}
	for _, key := range []string{
		settingsmodel.FullCIStackDepth, settingsmodel.PollOpenSeconds, settingsmodel.PollCISeconds, settingsmodel.CLIPrepare,
		settingsmodel.HostedPrepare, settingsmodel.DispatchBudget, settingsmodel.GitFetchBudget,
	} {
		t.Run(key, func(t *testing.T) {
			set(key, f.reader, "project", "90", 0, 403)
			set(key, f.writer, "project", "90", 0, 200)
			set(key, f.manager, "project", "91", 1, 200)
			set(key, f.writer, "project", nil, 2, 200)
			w := f.call(http.MethodGet, root+key+"/history?scope=project", f.reader, nil)
			expect(t, w, 200)
			var page opvars.Page
			decode(t, w, &page)
			if len(page.Items) != 3 || page.Items[0].Set || page.Items[2].Value != "90" {
				t.Fatal(page)
			}
			writer, manager := page.Items[2].ActorID, page.Items[1].ActorID
			if writer == "" || writer == manager || page.Items[0].ActorID != writer {
				t.Fatal("the history does not tell the writer from the manager", page)
			}
			if desc, _ := settingsmodel.Lookup(key); desc.ValidScope("instance") {
				set(key, f.writer, "instance", "90", 0, 403)
			}
		})
	}
	set(settingsmodel.HostedDispatch, f.writer, "project", "hold", 0, 403)
	set(settingsmodel.FullCIWorkflow, f.writer, "project", "ci.yml", 0, 403)
}

func TestIntegerSettingsKeepTheirBoundsAndScopes(t *testing.T) {
	f := setup(t)
	path := func(key string) string { return "/api/v1/projects/" + f.project + "/settings/" + key }
	set := func(key, token, scope, value string, status int) {
		t.Helper()
		expect(t, f.call(http.MethodPut, path(key), token, map[string]any{"scope": scope, "value": value, "expected_revision": 0}), status)
	}
	// Instance-only settings refuse a project value; bounds apply to both scopes.
	for _, invalid := range []string{"0", "17", "04", "four"} {
		set(settingsmodel.CLISlots, f.admin, "instance", invalid, 400)
	}
	// Backups refuse a capture released before 30 days.
	set(settingsmodel.CaptureDays, f.admin, "instance", "29", 400)
	set(settingsmodel.CLISlots, f.manager, "project", "2", 400)
	set(settingsmodel.CLISlots, f.admin, "instance", "2", 200)
	set(settingsmodel.PollOpenSeconds, f.manager, "project", "9", 400)
	set(settingsmodel.PollOpenSeconds, f.manager, "project", "120", 200)
	var tx *sql.Tx
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for key, want := range map[string]int{settingsmodel.CLISlots: 2, settingsmodel.PollOpenSeconds: 120, settingsmodel.CaptureDays: 30} {
		if got, err := opvars.IntSetting(t.Context(), tx, f.project, key); err != nil || got != want {
			t.Fatal(key, got, err)
		}
	}
	if got, err := opvars.IntSetting(t.Context(), tx, "", settingsmodel.CLISlots); err != nil || got != 2 {
		t.Fatal("instance read", got, err)
	}
}

// Saving must refuse what the store cannot read back: a longer value would block
// every later change of the setting and fail the backup check.
func TestLongestTextSettingStaysReadable(t *testing.T) {
	f := setup(t)
	path := "/api/v1/projects/" + f.project + "/settings/" + settingsmodel.FullCIMore
	set := func(value any, rev, status int) {
		t.Helper()
		expect(t, f.call(http.MethodPut, path, f.manager, map[string]any{"scope": "project", "value": value, "expected_revision": rev}), status)
	}
	list := func(size int) string {
		const three = `[{"workflow":"a.yml","label":"a","status":"a"},{"workflow":"b.yml","label":"run-the-b-checks","status":"b"},{"workflow":"c.yml","label":"c","status":"%s"}]`
		return fmt.Sprintf(three, strings.Repeat("c", size-len(three)+2))
	}
	set(list(opvarsmodel.MaxValueBytes+1), 0, 400)
	longest := list(opvarsmodel.MaxValueBytes)
	set(longest, 0, 200)
	w := f.call(http.MethodGet, path, f.reader, nil)
	expect(t, w, 200)
	var detail settingsmodel.Detail
	decode(t, w, &detail)
	if len(longest) != opvarsmodel.MaxValueBytes || detail.Value != longest {
		t.Fatal("the longest list did not come back as saved", len(longest), len(detail.Value))
	}
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	err = opvars.ValidateSnapshot(t.Context(), tx)
	_ = tx.Rollback()
	if err != nil {
		t.Fatal("the backup check refused a saved setting", err)
	}
	set(nil, 1, 200)
}
