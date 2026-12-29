package client

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestHealthIssuesPageTypedAdapter(t *testing.T) {
	const cursor = "synthetic.cursor"
	base, _ := url.Parse("https://synthetic.invalid")
	c := &Client{base: base, token: "synthetic-private-credential", identity: profile.Context{InstanceID: "instance-one", ProjectID: "project-one", WorkerID: "worker-one"}}
	var calls int
	c.http = &http.Client{Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/project-one/health/issues" {
			t.Fatal("wrong health list request", r.Method, r.URL)
		}
		query := r.URL.Query()
		if query.Get("limit") != "3" || query.Get("state") != "all" || r.Header.Get("X-FC-Worker") != "worker-one" {
			t.Fatal("lost existing list options or worker scope")
		}
		body := `{"visible":true,"operators_configured":false,"open_count":0,"open_critical_count":0,"issues":[]}`
		if calls == 1 {
			if query.Get("pagination") != "cursor-v1" || query.Get("cursor") != cursor {
				t.Fatal("lost pagination request")
			}
			body = `{"visible":true,"operators_configured":false,"open_count":0,"open_critical_count":0,"issues":[],"page":{"has_more":false}}`
		} else if query.Has("pagination") || query.Has("cursor") {
			t.Fatal("legacy reader opted into pagination")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	page, err := c.HealthIssuesPage(t.Context(), true, 3, cursor)
	if err != nil || page.Page == nil || page.Page.HasMore || page.Page.NextCursor != "" {
		t.Fatalf("terminal page: %#v %v", page, err)
	}
	legacy, err := c.HealthIssues(t.Context(), true, 3)
	if err != nil || legacy.Page != nil || calls != 2 {
		t.Fatalf("legacy response: %#v %v (calls %d)", legacy, err, calls)
	}
}
