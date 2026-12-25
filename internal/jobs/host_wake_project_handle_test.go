package jobs_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestWakeManagerProjectHandleMatchesOpaqueIdentity(t *testing.T) {
	a, project, _, _, _, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	manager := "wake-handle-manager"
	a.grant(project, manager, "read", "write", "manage")
	var handle string
	if err := a.store.DB().QueryRowContext(t.Context(), "SELECT handle FROM project_handles WHERE project_id=?", project).Scan(&handle); err != nil || handle == "" || handle == project {
		t.Fatalf("expected a distinct canonical project handle: %q, %v", handle, err)
	}
	cursor := ""
	for _, ref := range []string{project, handle} {
		response := a.call(http.MethodGet, "/api/v1/projects/"+ref+"/wake/attention?host=BenDesktop&cursor="+url.QueryEscape(cursor), manager, "", nil)
		progressOK(t, response, http.StatusOK)
		var page client.HostWakeAttentionPage
		decodeResponse(t, response, &page)
		if page.NextCursor == "" {
			t.Fatal("manager feed returned no cursor")
		}
		cursor = page.NextCursor
	}
}
