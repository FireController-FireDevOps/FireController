package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (f *fixture) grantWith(t *testing.T, project, token, body string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(token))
	value := require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/credentials", f.admin, core.NewID("key"), "", `{"token_sha256":"`+hex.EncodeToString(sum[:])+`",`+body+`}`), 200)
	return value["id"].(string)
}

func errorCode(t *testing.T, value map[string]any) string {
	t.Helper()
	failure, _ := value["error"].(map[string]any)
	code, _ := failure["code"].(string)
	return code
}

func TestProjectCursorKeepsArchiveFilter(t *testing.T) {
	f := setup(t)
	f.project(t, "owner/one")
	f.project(t, "owner/two")
	const path = "/api/v1/projects?limit=1"
	for _, filter := range []string{"", "&include_archived=true"} {
		page := require(t, request(f.handler, "GET", path+filter, f.admin, "", "", ""), 200)
		next := path + "&cursor=" + page["cursor"].(string)
		require(t, request(f.handler, "GET", next+filter, f.admin, "", "", ""), 200)
		if filter == "" {
			next += "&include_archived=true"
		}
		require(t, request(f.handler, "GET", next, f.admin, "", "", ""), 400)
	}
}

func TestProjectRegistrationRechecksCreatorAndLimitsDiscovery(t *testing.T) {
	f := setup(t)
	one := f.project(t, "owner/one")
	worker := f.worker(t, one, "First")
	f.project(t, "owner/two")
	manager := "synthetic-registration-manager"
	id := projectManagerGrant(t, f, one, manager)
	connector := "synthetic-registration-connector"
	f.grantWith(t, one, connector, `"permissions":["read"],"connector_worker_id":"`+worker+`"`)
	const path = "/api/v1/projects"
	const create = `{"name":"New","repository":"owner/three","worker_name":"First"}`
	require(t, request(f.handler, "POST", path, connector, "refuse-connector", "", create), 403)
	if items := require(t, request(f.handler, "GET", path, connector, "", "", ""), 200)["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != one {
		t.Fatal("connector did not see exactly its own project", items)
	}
	duplicate := require(t, request(f.handler, "POST", path, manager, "duplicate", "", `{"name":"Duplicate","repository":"owner/two"}`), 409)
	if errorCode(t, duplicate) != "repository_already_configured" || duplicate["error"].(map[string]any)["details"] != nil {
		t.Fatal("unexpected repository conflict detail", duplicate)
	}
	created := require(t, request(f.handler, "POST", path, manager, "register", "", create), 200)
	if created["manager_credential_id"] != id || created["worker_id"] == nil {
		t.Fatal("missing manager or first worker", created)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE grants SET can_manage=0 WHERE credential_id=?`, id); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "POST", path, manager, "register", "", create), 403)
}
