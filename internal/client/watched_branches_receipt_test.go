package client_test

import (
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
		write(w, 200, want)
	}))
	defer svc.Close()
	c := newClient(t, svc)
	defer c.Close()
	if got, err := c.WatchedBranches(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("watched branch selection changed: %+v, %v", got, err)
	}
}
