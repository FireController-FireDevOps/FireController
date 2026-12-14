package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestWatchedBranchesClientKeepsOrderedSelectionAndProject(t *testing.T) {
	branches := []string{"develop", "main"}
	want := client.WatchedBranches{ProjectID: "project-one", Revision: 2, Branches: branches}
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.Method == http.MethodPut {
			var req client.ReplaceWatchedBranchesRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ExpectedRevision != 1 || !reflect.DeepEqual(req.Branches, branches) {
				t.Errorf("unexpected ordinary watched branch selection: %+v, %v", req, err)
			}
		}
		write(w, 200, want)
	}))
	defer svc.Close()
	c := newClient(t, svc)
	defer c.Close()
	for _, call := range []func() (client.WatchedBranches, error){
		func() (client.WatchedBranches, error) { return c.WatchedBranches(t.Context()) },
		func() (client.WatchedBranches, error) {
			return c.ReplaceWatchedBranches(t.Context(), "ordinary-branch-order", client.ReplaceWatchedBranchesRequest{ExpectedRevision: 1, Branches: branches})
		},
	} {
		if got, err := call(); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("watched branch selection changed: %+v, %v", got, err)
		}
	}
}
