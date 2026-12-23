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
		require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/workers", token, core.NewID("key"), worker, `{"name":"`+core.NewID("w")+`"}`), want)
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
