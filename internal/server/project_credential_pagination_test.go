package server_test

import "testing"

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
