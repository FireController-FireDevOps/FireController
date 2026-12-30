package reviewexec

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// policyHTTPFixture serves the policy read route and the settings route that
// now owns every policy write.
func policyHTTPFixture(t *testing.T) (*attemptFixture, string) {
	t.Helper()
	f := policyFixture(t)
	mux := http.NewServeMux()
	f.e.Register(mux)
	opvars.Register(mux, f.store, f.e.SettingStores()...)
	f.handler = mux
	return f, "/api/v1/projects/" + attemptProject + "/reviews/policy"
}

func policySettingPath(project, key string) string {
	return "/api/v1/projects/" + project + "/settings/" + key
}

func policySetting(value string, revision int) string {
	return fmt.Sprintf(`{"scope":"project","value":%q,"expected_revision":%d}`, value, revision)
}

func TestPolicyHTTPSettingsWriteAndRead(t *testing.T) {
	f, path := policyHTTPFixture(t)
	evidenceHTTPRequire(t, f.request("GET", path, f.reader, "", ""), 409, "reviews_policy_unconfigured")
	channels := policySettingPath(attemptProject, settingsmodel.RequiredChannels)
	files := policySettingPath(attemptProject, settingsmodel.MaxReviewFiles)
	// Other policy fields build on a configured policy.
	evidenceHTTPRequire(t, f.request("PUT", files, f.writer, "early-files", policySetting("10", 0)), 409, "reviews_policy_unconfigured")
	evidenceHTTPRequire(t, f.request("PUT", channels, f.writer, "first-policy", policySetting("hosted,cli", 0)), 200, "")
	before := policyState(t, f)
	value := evidenceHTTPRequire(t, f.request("GET", path, f.reader, "", ""), 200, "")
	policy, ok := value["policy"].(map[string]any)
	if !ok || value["revision"] != float64(1) || policy["max_review_files"] != float64(0) || !reflect.DeepEqual(policy["required_channels"], []any{"hosted", "cli"}) {
		t.Fatal("policy record lost order or zero default", value)
	}
	if policyState(t, f) != before {
		t.Fatal("GET policy changed stored state")
	}
	evidenceHTTPRequire(t, f.request("PUT", files, f.admin, "second-policy", policySetting("100000", 1)), 200, "")
	evidenceHTTPRequire(t, f.request("PUT", files, f.admin, "stale", policySetting("5", 1)), 409, "setting_revision_conflict")
	current := evidenceHTTPRequire(t, f.request("GET", path, f.writer, "", ""), 200, "")
	if current["revision"] != float64(2) || current["policy"].(map[string]any)["max_review_files"] != float64(100000) {
		t.Fatal("stale write changed current policy", current)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_policy_config`) != 2 {
		t.Fatal("policy setting writes duplicated or omitted revisions")
	}
	for _, table := range []string{"review_execution_config", "review_operations", "review_execution_attempts"} {
		if attemptCount(t, f.store, "SELECT count(*) FROM "+table) != 0 {
			t.Fatal("policy setting changed execution", table)
		}
	}
	// The old write route is gone; only GET remains.
	if w := f.request("POST", path, f.admin, "old-route", `{}`); w.Code != 405 {
		t.Fatal("old policy write route still served", w.Code)
	}
}

func TestPolicyHTTPSettingsAuthorizationAndCookie(t *testing.T) {
	f, path := policyHTTPFixture(t)
	channels := policySettingPath(attemptProject, settingsmodel.RequiredChannels)
	before := policyState(t, f)
	evidenceHTTPRequire(t, f.request("GET", path, "", "", ""), 401, "unauthorized")
	evidenceHTTPRequire(t, f.request("GET", path, f.other, "", ""), 403, "forbidden")
	for _, token := range []string{f.reader, f.other} {
		evidenceHTTPRequire(t, f.request("PUT", channels, token, "denied", policySetting("cli", 0)), 403, "forbidden")
	}
	r := httptest.NewRequest("PUT", channels, strings.NewReader(policySetting("cli", 0)))
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("X-FC-Instance", "instance_other")
	r.Header.Set("Idempotency-Key", "denied")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	evidenceHTTPRequire(t, w, 409, "instance_mismatch")
	if policyState(t, f) != before {
		t.Fatal("unauthorized or wrong-instance requests changed policy")
	}
	evidenceHTTPRequire(t, f.request("PUT", channels, f.admin, "configured", policySetting("hosted,cli", 0)), 200, "")
	otherPath := strings.Replace(path, attemptProject, otherAttemptProject, 1)
	evidenceHTTPRequire(t, f.request("GET", otherPath, f.other, "", ""), 409, "reviews_policy_unconfigured")
	// A reader's browser session cannot write policy settings.
	login := httptest.NewRequest("POST", "http://localhost/api/v1/projects/"+attemptProject+"/browser-session", nil)
	login.SetPathValue("project_id", attemptProject)
	login.Header.Set("Authorization", "Bearer "+f.reader)
	login.Header.Set("X-FC-Instance", f.store.InstanceID())
	id := strings.Repeat("a", 32)
	_, cookie, err := f.store.CreateBrowserSession(login, id)
	if err != nil {
		t.Fatal(err)
	}
	before = policyState(t, f)
	for _, x := range []struct {
		method, path, body string
		status             int
	}{{"GET", path, "", 200}, {"GET", otherPath, "", 403}, {"PUT", channels, policySetting("cli", 1), 403}} {
		r := httptest.NewRequest(x.method, "http://localhost"+x.path, strings.NewReader(x.body))
		r.Header.Set("X-FC-Browser-Session", id)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		r.Header.Set("Idempotency-Key", "cookie-denied")
		r.Header.Set("Origin", "http://localhost")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != x.status {
			t.Fatal(x.method, x.path, w.Code, w.Body.String())
		}
	}
	if policyState(t, f) != before {
		t.Fatal("cookie reads/denied write changed policy")
	}
}

func TestPolicyHTTPSettingsRejectInvalidValuesWithoutMutation(t *testing.T) {
	f, path := policyHTTPFixture(t)
	channels := policySettingPath(attemptProject, settingsmodel.RequiredChannels)
	files := policySettingPath(attemptProject, settingsmodel.MaxReviewFiles)
	evidenceHTTPRequire(t, f.request("PUT", channels, f.admin, "configured", policySetting("hosted,cli", 0)), 200, "")
	before := policyState(t, f)
	for _, value := range []string{"", "cli,cli", "manual", "CLI"} {
		evidenceHTTPRequire(t, f.request("PUT", channels, f.admin, "bad-"+value, policySetting(value, 1)), 400, "")
	}
	for _, value := range []string{"-1", "0.5", "100001", "many"} {
		evidenceHTTPRequire(t, f.request("PUT", files, f.admin, "bad-"+value, policySetting(value, 1)), 400, "")
	}
	evidenceHTTPRequire(t, f.request("PUT", channels, f.admin, "", policySetting("cli", 1)), 400, "idempotency_key_required")
	for _, query := range []string{"?limit=1", "?unexpected=1", "?x=1&x=2", "?x=%zz"} {
		evidenceHTTPRequire(t, f.request("GET", path+query, f.reader, "", ""), 400, "validation_failed")
	}
	if policyState(t, f) != before {
		t.Fatal("invalid setting values changed policy")
	}
}
