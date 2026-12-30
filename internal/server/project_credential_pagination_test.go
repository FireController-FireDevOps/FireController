package server_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestProjectCredentialPagesKeepVisibleRowsAndSharedHandles(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/primary")
	manager := "synthetic-credential-pagination-manager"
	managerID := projectManagerGrant(t, f, project, manager)
	shared := f.grant(t, project, "synthetic-credential-pagination-shared", false)
	for i := range 34 {
		f.grant(t, project, fmt.Sprintf("synthetic-metadata-pagination-%03d", i), false)
	}
	otherProjects := make([]string, 35)
	for i := range otherProjects {
		other := fmt.Sprintf("project_%032x", 1000+i)
		otherProjects[i] = other
		if _, err := f.store.DB().Exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,'Other project',?,?)`, other, 1000+i, fmt.Sprintf("owner/other-%02d", i)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`INSERT INTO project_handles(project_id,handle) VALUES(?,?)`, other, fmt.Sprintf("p%02d%s", i, strings.Repeat("x", 60))); err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage)
			SELECT credential_id,?,1,CASE WHEN credential_id=? AND ?=0 THEN 1 ELSE 0 END,
			CASE WHEN credential_id=? AND ?=0 THEN 1 ELSE 0 END
			FROM grants WHERE project_id=? AND (?<>34 OR credential_id<>?)`,
			other, managerID, i, managerID, i, project, i, managerID); err != nil {
			t.Fatal(err)
		}
	}

	path := "/api/v1/projects/" + project + "/credentials"
	get := func(path string, status int) map[string]any {
		r := request(f.handler, http.MethodGet, path, manager, "", "", "")
		if r.Body.Len() > 256<<10 {
			t.Fatalf("page exceeded the credential response budget: %d", r.Body.Len())
		}
		return require(t, r, status)
	}
	initial := get(path, http.StatusOK)
	next, _ := initial["cursor"].(string)
	if next == "" || len(initial["items"].([]any)) != 32 {
		t.Fatal("missing credential continuation")
	}
	follow := path + "?cursor=" + url.QueryEscape(next)
	replay := get(follow, http.StatusOK)
	if got := fmt.Sprint(get(follow, http.StatusOK)); got != fmt.Sprint(replay) {
		t.Fatal("unchanged credential continuation did not replay the same rows")
	}

	seen := map[string]bool{}
	previous := ""
	var entry map[string]any
	for _, result := range []map[string]any{initial, replay} {
		for _, record := range result["items"].([]any) {
			row := record.(map[string]any)
			id := row["id"].(string)
			if seen[id] || id <= previous {
				t.Fatal("credential row duplicated or moved backwards")
			}
			seen[id], previous = true, id
			if n := len(row["other_projects"].([]any)); n != 32 {
				t.Fatalf("bounded shared handle page returned %d rows", n)
			}
			if id == shared {
				entry = row
			}
		}
	}
	if len(seen) != 36 || entry == nil || replay["cursor"] != nil {
		t.Fatal("credential traversal was not complete")
	}
	handles := entry["other_projects"].([]any)
	inner, _ := entry["other_projects_cursor"].(string)
	if len(handles) != 32 || inner == "" {
		t.Fatal("missing shared project continuation")
	}
	makeInner := func(id, token string) string {
		return path + "?credential_id=" + url.QueryEscape(id) + "&cursor=" + url.QueryEscape(token)
	}
	for _, invalid := range []string{path + "?cursor=invalid", path + "?cursor=" + url.QueryEscape(inner), makeInner(managerID, inner), makeInner(shared, next), "/api/v1/projects/" + otherProjects[0] + "/credentials?cursor=" + url.QueryEscape(next)} {
		if code := errorCode(t, get(invalid, http.StatusBadRequest)); code != "validation_failed" {
			t.Fatalf("wrong typed refusal: %s", code)
		}
	}
	continuation := makeInner(shared, inner)
	items := get(continuation, http.StatusOK)["items"].([]any)
	rest := items[0].(map[string]any)
	if n := rest["other_projects"].([]any); len(n) != 2 || !strings.HasPrefix(n[0].(string), "p32") || !strings.HasPrefix(n[1].(string), "p33") || rest["other_projects_cursor"] != nil {
		t.Fatal("shared project traversal omitted, duplicated or exposed a hidden handle")
	}
	if _, err := f.store.DB().Exec(`DELETE FROM grants WHERE credential_id=? AND project_id=?`, managerID, otherProjects[32]); err != nil {
		t.Fatal(err)
	}
	items = get(continuation, http.StatusOK)["items"].([]any)
	if n := items[0].(map[string]any)["other_projects"].([]any); len(n) != 1 || !strings.HasPrefix(n[0].(string), "p33") {
		t.Fatal("continuation did not recheck current sharing")
	}
	if _, err := f.store.DB().Exec(`DELETE FROM grants WHERE credential_id=? AND project_id=?`, shared, project); err != nil {
		t.Fatal(err)
	}
	if code := errorCode(t, get(continuation, http.StatusNotFound)); code != "not_found" {
		t.Fatalf("withdrawn grant returned %s", code)
	}
}

func TestAdminSeesSharedCredentialProjectsWithoutGrants(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	id := f.grant(t, one, "synthetic-credential-admin-shared", false)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+two+"/credentials/"+id, f.admin, "share", "", `{"permissions":["read"]}`), 200)
	handle := require(t, request(f.handler, "GET", "/api/v1/projects/"+two, f.admin, "", "", ""), 200)["handle"]
	rows := require(t, request(f.handler, "GET", "/api/v1/projects/"+one+"/credentials", f.admin, "", "", ""), 200)["items"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != id {
		t.Fatal("missing shared credential", rows)
	}
	handles, _ := rows[0].(map[string]any)["other_projects"].([]any)
	if len(handles) != 1 || handles[0] != handle {
		t.Fatalf("administrator sees shared projects %v, want [%v]", handles, handle)
	}

	const manager = "synthetic-credential-only-one-project"
	projectManagerGrant(t, f, one, manager)
	rows = require(t, request(f.handler, "GET", "/api/v1/projects/"+one+"/credentials", manager, "", "", ""), 200)["items"].([]any)
	for _, item := range rows {
		row := item.(map[string]any)
		if row["id"] == id {
			if row["other_projects"] != nil || row["other_projects_cursor"] != nil {
				t.Fatal("manager saw a project outside their grants", row)
			}
			return
		}
	}
	t.Fatal("manager lost the shared credential")
}
