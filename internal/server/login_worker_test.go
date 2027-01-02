package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// An agent's login acts as one worker unless a manager asks for more. People's
// logins, and logins made before this rule, keep working as they did.
func TestReadWriteLoginNeedsItsWorkerNamed(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	one, two := f.worker(t, project, "One"), f.worker(t, project, "Two")
	grant := func(token, body string, want int) map[string]any {
		t.Helper()
		sum := sha256.Sum256([]byte(token))
		return require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/credentials", f.admin, core.NewID("key"), "", `{"token_sha256":"`+hex.EncodeToString(sum[:])+`",`+body+`}`), want)
	}
	// Creating a worker needs write, and the acting worker is in the header.
	write := func(token, worker string, want int) {
		t.Helper()
		require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/workers", token, core.NewID("key"), worker, `{"worker_type":"permanent","name":"`+core.NewID("w")+`"}`), want)
	}

	before := count(t, f.store, "credentials")
	if code := errorCode(t, grant("unnamed-login-token", `"permissions":["read","write"]`, http.StatusBadRequest)); code != "login_worker_required" {
		t.Fatalf("an unnamed read and write login returned %q", code)
	}
	if code := errorCode(t, grant("both-login-token", `"permissions":["read","write"],"connector_worker_id":"`+one+`","any_worker":true`, http.StatusBadRequest)); code != "validation_failed" {
		t.Fatalf("one worker and every worker together returned %q", code)
	}
	if after := count(t, f.store, "credentials"); after != before {
		t.Fatalf("a refused login was stored: %d before, %d after", before, after)
	}

	grant("agent-login-token", `"permissions":["read","write"],"connector_worker_id":"`+one+`"`, 200)
	write("agent-login-token", one, 200)
	write("agent-login-token", two, http.StatusForbidden)

	grant("every-worker-token", `"permissions":["read","write"],"any_worker":true`, 200)
	write("every-worker-token", one, 200)
	write("every-worker-token", two, 200)

	grant("reader-token", `"permissions":["read"]`, 200)
	grant("manager-token", `"permissions":["manage"]`, 200)
	write("manager-token", two, 200)

	// A login stored before the rule has no worker and no marker.
	sum := sha256.Sum256([]byte("older-login-token"))
	if _, err := f.store.DB().Exec(`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES('credential_older','principal_older',?,0,0)`, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('credential_older',?,1,1,0)`, project); err != nil {
		t.Fatal(err)
	}
	write("older-login-token", one, 200)
	write("older-login-token", two, 200)
}

// Giving a read-only login write is the same choice as making a new one.
func TestGivingAReaderWriteNeedsItsWorkerNamed(t *testing.T) {
	f := setup(t)
	project, other := f.project(t, "owner/one"), f.project(t, "owner/two")
	one, two := f.worker(t, project, "One"), f.worker(t, project, "Two")
	reader := func(token string) string {
		t.Helper()
		sum := sha256.Sum256([]byte(token))
		body := require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/credentials", f.admin, core.NewID("key"), "", `{"token_sha256":"`+hex.EncodeToString(sum[:])+`","permissions":["read"]}`), 200)
		return body["id"].(string)
	}
	change := func(id, from, to, choice string, want int) map[string]any {
		t.Helper()
		return require(t, request(f.handler, "PUT", "/api/v1/projects/"+project+"/credentials/"+id, f.admin, core.NewID("key"), "", `{"expected_permissions":[`+from+`],"permissions":[`+to+`]`+choice+`}`), want)
	}
	write := func(token, worker string, want int) {
		t.Helper()
		require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/workers", token, core.NewID("key"), worker, `{"worker_type":"permanent","name":"`+core.NewID("w")+`"}`), want)
	}
	const read, readWrite, manage = `"read"`, `"read","write"`, `"read","write","manage"`
	asOne, asAny := `,"connector_worker_id":"`+one+`"`, `,"any_worker":true`

	agent := reader("agent-reader-token")
	if code := errorCode(t, change(agent, read, readWrite, "", http.StatusBadRequest)); code != "login_worker_required" {
		t.Fatalf("an unnamed raise returned %q", code)
	}
	change(agent, read, readWrite, asOne+asAny, http.StatusBadRequest)
	change(agent, read, manage, asOne, http.StatusBadRequest)
	write("agent-reader-token", one, http.StatusForbidden)
	change(agent, read, readWrite, asOne, 200)
	write("agent-reader-token", one, 200)
	write("agent-reader-token", two, http.StatusForbidden)
	// It keeps its worker, so later changes ask nothing.
	change(agent, readWrite, read, "", 200)
	change(agent, read, readWrite, "", 200)
	write("agent-reader-token", two, http.StatusForbidden)

	every := reader("every-reader-token")
	change(every, read, readWrite, asAny, 200)
	write("every-reader-token", two, 200)

	person := reader("person-reader-token")
	change(person, read, manage, "", 200)

	// Tying a login used elsewhere to one worker would cut off its other project.
	shared := reader("shared-reader-token")
	if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES(?,?,1,0,0)`, shared, other); err != nil {
		t.Fatal(err)
	}
	if code := errorCode(t, change(shared, read, readWrite, asOne, http.StatusBadRequest)); code != "validation_failed" {
		t.Fatalf("tying a shared login returned %q", code)
	}
	change(shared, read, readWrite, asAny, 200)
	require(t, request(f.handler, "GET", "/api/v1/projects/"+other+"/workers", "shared-reader-token", "", "", ""), 200)
}

// A login that names no worker acts as every worker wherever it can write, so
// adding it to a project with write has to say so.
func TestAddingALoginWithWriteNeedsEveryWorkerSaid(t *testing.T) {
	f := setup(t)
	from, to := f.project(t, "owner/one"), f.project(t, "owner/two")
	worker := f.worker(t, to, "One")
	add := func(token, body string, want int) map[string]any {
		t.Helper()
		id := f.grantWith(t, from, token, `"permissions":["read"]`)
		return require(t, request(f.handler, "POST", "/api/v1/projects/"+to+"/credentials/"+id, f.admin, core.NewID("key"), "", body), want)
	}
	if code := errorCode(t, add("unsaid-login-token", `{"permissions":["read","write"]}`, http.StatusBadRequest)); code != "login_worker_required" {
		t.Fatalf("adding write without a choice returned %q", code)
	}
	add("tied-login-token", `{"permissions":["read","write"],"worker_ids":["`+worker+`"]}`, http.StatusBadRequest)
	add("reader-login-token", `{"permissions":["read"]}`, 200)
	add("manager-login-token", `{"permissions":["manage"]}`, 200)
	add("every-login-token", `{"permissions":["read","write"],"worker_ids":["*"]}`, 200)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+to+"/workers", "every-login-token", core.NewID("key"), worker, `{"worker_type":"permanent","name":"Three"}`), 200)
	// It is still a personal login, so it keeps reading its first project.
	if bound := count(t, f.store, "connector_credentials"); bound != 0 {
		t.Fatalf("the login was tied to %d workers", bound)
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+from+"/workers", "every-login-token", "", "", ""), 200)
}
