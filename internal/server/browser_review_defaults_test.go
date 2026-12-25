package server_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

func TestBrowserReviewEnrollmentDefaultsReadWithoutPolicyMutation(t *testing.T) {
	f := setup(t)
	if err := reviewexec.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	e, err := reviewexec.New(f.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.Register(f.handler.(*http.ServeMux))
	project, other := f.project(t, "owner/one"), f.project(t, "owner/two")
	token := "synthetic-browser-policy-reader-1234567"
	f.grant(t, project, token, false)
	path := "/api/v1/projects/" + project + "/reviews/policy"
	body := `{"expected_revision":0,"required_channels":["cli","hosted"],"paused_channels":[],"max_review_files":100}`
	require(t, request(f.handler, "POST", path, f.admin, "fixture-policy", "", body), 200)
	id := strings.Repeat("a", 32)
	cookie := browserLogin(t, f, project, token, id, "localhost")
	value := require(t, browserRequest(f, "GET", path+"?view=effective_round_defaults", "", id, "", "localhost", cookie), 200)
	if value["project_id"] != project || value["effective_round_defaults"].(map[string]any)["mode"] != "legacy" {
		t.Fatal(value)
	}
	require(t, browserRequest(f, "GET", "/api/v1/projects/"+other+"/reviews/policy?view=effective_round_defaults", "", id, "", "localhost", cookie), 403)
	adminID := strings.Repeat("b", 32)
	adminCookie := browserActionsLogin(t, f, project, f.admin, adminID, true)
	worker := f.worker(t, project, "Configured worker")
	before := count(t, f.store, "review_policy_config")
	updated := strings.Replace(body, `"expected_revision":0`, `"expected_revision":1`, 1)
	require(t, serveBrowserAction(f, browserActionRequest(f, "POST", path, adminID, adminCookie, worker, "refused", updated)), 403)
	if count(t, f.store, "review_policy_config") != before {
		t.Fatal("browser mutated policy")
	}
}
