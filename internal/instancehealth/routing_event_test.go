package instancehealth_test

import (
	"net/http"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Each change to who gets alerts says who made it and what it replaced.
func TestOperatorChangeRecordsWhoAndWhat(t *testing.T) {
	f := setup(t)
	f.route()
	w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/settings/"+settingsmodel.Operators, f.admin, "", map[string]any{"scope": "instance", "value": nil, "expected_revision": 2})
	if w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	var before, after, actor, admin string
	if err := f.store.DB().QueryRow(`SELECT json_extract(payload_json,'$.before.operators[0]'),json_extract(payload_json,'$.after.operators'),actor_id,
 (SELECT principal_id FROM credentials WHERE is_admin=1) FROM events WHERE event_type='instance.health.routing_changed' AND revision=3`).Scan(&before, &after, &actor, &admin); err != nil {
		t.Fatal(err)
	}
	if before != f.operator || after != "[]" || actor != admin {
		t.Fatal(before, after, actor, admin)
	}
}
