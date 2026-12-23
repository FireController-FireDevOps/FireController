package opvars_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// A manager of the operations home project may change site-wide settings there.
// Every other project's manager, and a home manager in another project, may not.
func TestOperationsHomeManagersChangeSiteWideSettings(t *testing.T) {
	f := setup(t)
	key := settingsmodel.AutoRestack
	otherManager := f.grant(f.other, "other-manager", "manage")
	put := func(project, token, key, idempotency, scope, value string, revision int) *httptest.ResponseRecorder {
		return f.callKey(http.MethodPut, "/api/v1/projects/"+project+"/settings/"+key, token, idempotency,
			map[string]any{"scope": scope, "value": value, "expected_revision": revision})
	}
	home := func(project string) {
		t.Helper()
		if _, err := f.store.DB().Exec(`INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,?,'test','2026-12-23T00:00:00Z')
 ON CONFLICT(id) DO UPDATE SET operations_home_project_id=excluded.operations_home_project_id`, project); err != nil {
			t.Fatal(err)
		}
	}

	// Without an operations home, only the instance administrator has the right.
	expect(t, put(f.project, f.manager, key, "no-home", "instance", "on", 0), 403)

	home(f.project)
	expect(t, put(f.project, f.writer, key, "writer", "instance", "on", 0), 403)
	expect(t, put(f.other, otherManager, key, "other-manager", "instance", "on", 0), 403)
	expect(t, put(f.other, f.manager, key, "home-manager-elsewhere", "instance", "on", 0), 403)
	expect(t, put(f.project, f.manager, key, "home-manager", "instance", "on", 0), 200)
	expect(t, put(f.other, f.admin, key, "admin", "instance", "off", 1), 200)

	// The operations home decides who has the right, so it stays with the
	// instance administrator. So do quiet time and instance-wide operator variables.
	expect(t, put(f.project, f.manager, settingsmodel.OperationsHome, "move-home", "instance", f.other, 0), 403)
	expect(t, put(f.project, f.manager, settingsmodel.QuietUntil, "quiet", "instance", "8h", 0), 403)
	expect(t, f.set(f.manager, f.project, "example.key", "instance", "on", nil), 403)

	// The right is checked again when an old request is repeated.
	home(f.other)
	expect(t, put(f.project, f.manager, key, "home-manager", "instance", "on", 0), 403)
	expect(t, put(f.other, otherManager, key, "new-home-manager", "instance", "on", 2), 200)
}
