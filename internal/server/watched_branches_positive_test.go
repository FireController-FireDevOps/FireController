package server_test

import (
	"context"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestWatchedBranchesExplicitZeroReplayAndActiveInventory(t *testing.T) {
	f := setup(t)
	ids := map[string]int64{"owner/active-watch": 1, "owner/empty-watch": 2, "owner/archived-watch": 3}
	f.handler = server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: ids[repository], FullName: repository}, nil
	}))
	active := f.project(t, "owner/active-watch")
	empty := f.project(t, "owner/empty-watch")
	archived := f.project(t, "owner/archived-watch")
	watchPath := func(project string) string {
		return "/api/v1/projects/" + project + "/watched-branches"
	}
	activeBody := "{\"expected_revision\":0,\"branches\":[\"main\",\"release/one\"]}"
	first := require(t, request(f.handler, "PUT", watchPath(active), f.admin, "watch-active", "", activeBody), 200)
	replay := require(t, request(f.handler, "PUT", watchPath(active), f.admin, "watch-active", "", activeBody), 200)
	if first["revision"] != float64(1) || replay["revision"] != first["revision"] {
		t.Fatalf("invalid initial watch revision/replay: %v %v", first, replay)
	}
	require(t, request(f.handler, "PUT", watchPath(empty), f.admin, "watch-empty", "", "{\"expected_revision\":0,\"branches\":[]}"), 200)
	require(t, request(f.handler, "PUT", watchPath(archived), f.admin, "watch-archived", "", "{\"expected_revision\":0,\"branches\":[\"main\"]}"), 200)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+archived+"/archive", f.admin, "archive-with-watch", "", "{}"), 200)
	watches, err := core.AllWatchedBranches(t.Context(), f.store.DB())
	if err != nil || len(watches) != 1 || watches[0].ProjectID != active || !slices.Equal(watches[0].Branches, []string{"main", "release/one"}) {
		t.Fatalf("unexpected active watch inventory: %v (%v)", watches, err)
	}
}
