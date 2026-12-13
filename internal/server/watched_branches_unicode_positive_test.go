package server_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/benhook1013/FireController/internal/client"
	"github.com/benhook1013/FireController/internal/core"
)

func TestWatchedBranchesAcceptOrdinaryUnicodeNames(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/watch")
	branches := []string{"main", "release/日本語", "team/été"}
	for _, branch := range branches {
		if !core.ValidBranchName(branch) || !client.ValidWatchedBranch(branch) {
			t.Fatalf("ordinary Unicode branch was rejected: %q", branch)
		}
	}
	path := "/api/v1/projects/" + project + "/watched-branches"
	input, err := json.Marshal(client.ReplaceWatchedBranchesRequest{Branches: branches})
	if err != nil {
		t.Fatal(err)
	}
	put := request(f.handler, "PUT", path, f.admin, "watch-ordinary-unicode", "", string(input))
	get := request(f.handler, "GET", path, f.admin, "", "", "")
	for _, response := range []struct {
		code int
		body []byte
	}{{put.Code, put.Body.Bytes()}, {get.Code, get.Body.Bytes()}} {
		var got core.WatchedBranches
		if response.code != 200 || json.Unmarshal(response.body, &got) != nil || got.ProjectID != project || got.Revision != 1 || !slices.Equal(got.Branches, branches) {
			t.Fatalf("ordinary branch receipt or read changed: status=%d result=%+v", response.code, got)
		}
	}
}
