package jobs_test

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRecordHistoryPagesKeepDistinctCursors(t *testing.T) {
	a, p, token, _, base := progressFixture(t)
	id := strings.TrimPrefix(base, "/api/v1/projects/"+p+"/jobs/")
	req := httptest.NewRequest("GET", base, nil)
	req.SetPathValue("project_id", p)
	req.Header.Set("Authorization", "Bearer "+token)
	scope, err := a.store.Scope(req, "read")
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{
		"/checklist/history": "job-checklist:" + p + ":" + id + ":revision-desc",
		"/summary/history":   "job-summary:" + p + ":" + id + ":revision-desc",
		"/updates":           "job-updates:" + p + ":" + id + ":sequence-desc",
	}
	for path := range paths {
		r := a.call("GET", base+path, token, "", nil)
		progressOK(t, r, 200)
		if r.Body.String() != "{\"items\":[],\"has_more\":false}\n" {
			t.Fatal(path, r.Body.String())
		}
	}
	for i, text := range []string{"first", "second"} {
		progressOK(t, a.call("PUT", base+"/checklist", token, "check-"+text, progressReplace(1, int64(i), []progressItem{{ID: "step", Text: text}})), 200)
		progressOK(t, a.call("PUT", base+"/summary", token, "summary-"+text, summaryBody(1, int64(i), text, "summary")), 200)
		_, err := a.store.DB().Exec(`INSERT INTO job_updates(id,project_id,job_id,job_revision,actor_id,worker_id,body,evidence_json,created_at)
			VALUES(?,?,?,1,'writer','',?,'[]','2026-01-01T00:00:00Z')`, "update-"+text, p, id, text)
		if err != nil {
			t.Fatal(err)
		}
	}
	for path := range paths {
		t.Run(path, func(t *testing.T) {
			cursor := ""
			for _, want := range []string{"second", "first"} {
				r := a.call("GET", base+path+"?limit=1"+cursor, token, "", nil)
				progressOK(t, r, 200)
				var page struct {
					Items   []map[string]any
					Cursor  string
					HasMore bool `json:"has_more"`
				}
				decodeResponse(t, r, &page)
				if len(page.Items) != 1 || !strings.Contains(r.Body.String(), `"`+want+`"`) || page.HasMore != (want == "second") || page.HasMore != (page.Cursor != "") {
					t.Fatal(path, r.Body.String())
				}
				if page.HasMore {
					if page.Cursor != a.store.Cursor(scope, paths[path], "2") {
						t.Fatal("cursor changed from the original filter or position")
					}
					cursor = "&cursor=" + url.QueryEscape(page.Cursor)
					for other := range paths {
						if other != path {
							primaryError(t, a.call("GET", base+other+"?limit=1"+cursor, token, "", nil), 400, "validation_failed")
						}
					}
				}
			}
		})
	}
}
