package server_test

import (
	"net/http"
	"testing"
)

func TestCredentialInventoryStaticGrantsAndAuthorizedSharedProjects(t *testing.T) {
	f := setup(t)
	first := f.project(t, "owner/one")
	second := f.project(t, "owner/two")
	manager := "synthetic-inventory-manager"
	managerID := projectManagerGrant(t, f, first, manager)
	shared := f.grant(t, first, "synthetic-shared-inventory-grant", true)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+second+"/credentials/"+shared, f.admin, "share-inventory-grant", "", "{\"permissions\":[\"read\"]}"), http.StatusOK)
	secondProject := require(t, request(f.handler, "GET", "/api/v1/projects/"+second, f.admin, "", "", ""), http.StatusOK)
	handle := secondProject["handle"].(string)
	list := func(token string) map[string]any {
		t.Helper()
		out := require(t, request(f.handler, "GET", "/api/v1/projects/"+first+"/credentials", token, "", "", ""), http.StatusOK)
		for _, candidate := range out["items"].([]any) {
			row := candidate.(map[string]any)
			if row["id"] == shared {
				return row
			}
		}
		t.Fatal("static credential omitted")
		return nil
	}
	check := func() {
		t.Helper()
		admin := list(f.admin)
		others, _ := admin["other_projects"].([]any)
		if len(others) != 1 || others[0] != handle || admin["oauth_client"] != nil {
			t.Fatal("instance administrator list lost its readable shared project or invented OAuth metadata")
		}
		if visible := list(manager)["other_projects"]; visible != nil {
			t.Fatal("manager list did not retain the explicit other-project grant rule")
		}
	}
	check()
	if err := f.store.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	check()
	require(t, request(f.handler, "POST", "/api/v1/projects/"+second+"/credentials/"+managerID, f.admin,
		"allow-manager-to-read-shared-project", "", `{"permissions":["read"]}`), http.StatusOK)
	visible, _ := list(manager)["other_projects"].([]any)
	if len(visible) != 1 || visible[0] != handle {
		t.Fatal("manager with explicit read access did not see the shared project handle")
	}
}
