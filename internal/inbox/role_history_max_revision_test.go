package inbox_test

import (
	"math"
	"net/http"
	"net/url"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestRoleHistoryIncludesLastWritableRevision(t *testing.T) {
	f := setup(t)
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	const role = "retained-final-revision"
	const at = "2026-01-01T00:00:00Z"
	// Retain the last two revisions of an existing role. Use the actual
	// mutation handler for the final legal change, not a fabricated terminal row.
	if _, err := f.store.DB().Exec("INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,?,?,?,?,?)", f.a, role, f.sender, int64(math.MaxInt64-1), "actor", at); err != nil {
		t.Fatal(err)
	}
	for _, revision := range []int64{math.MaxInt64 - 2, math.MaxInt64 - 1} {
		if _, err := f.store.DB().Exec("INSERT INTO project_role_history(project_id,role,revision,worker_id,actor_id,actor_worker_id,created_at) VALUES(?,?,?,?,?,?,?)", f.a, role, revision, f.sender, "actor", f.sender, at); err != nil {
			t.Fatal(err)
		}
	}
	path := f.path(f.a, "roles/"+role)
	var receipt inbox.Role
	decode(t, f.request(http.MethodPut, path, f.clientA, f.sender, "last-legal-role-change", map[string]any{"expected_revision": int64(math.MaxInt64 - 1), "worker_id": f.recipient}), http.StatusOK, &receipt)
	if receipt.Revision != math.MaxInt64 || receipt.WorkerID != f.recipient {
		t.Fatal("last legal role revision did not commit", receipt)
	}
	errorCode(t, f.request(http.MethodPut, path, f.clientA, f.sender, "overflow-role-change", map[string]any{"expected_revision": int64(math.MaxInt64), "worker_id": f.sender}), http.StatusBadRequest, "invalid_revision")
	cursor := ""
	for i, want := range []int64{math.MaxInt64, math.MaxInt64 - 1, math.MaxInt64 - 2} {
		var page inbox.RoleHistoryPage
		query := path + "/history?limit=1"
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		decode(t, f.request(http.MethodGet, query, f.clientA, f.sender, "", nil), http.StatusOK, &page)
		more := i != 2
		if len(page.Items) != 1 || page.Items[0].Revision != want || page.HasMore != more || (page.Cursor != "") != more {
			t.Fatalf("history page %d: want revision %d, more=%v: %+v", i+1, want, more, page)
		}
		cursor = page.Cursor
	}
}
