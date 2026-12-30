package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerview"
	"testing"
)

func TestWorkerViewsDoNotMixManagementWithOrdinaryLists(t *testing.T) {

	reply := client.Page[client.Worker]{Items: []client.Worker{{ID: "worker-one", ProjectID: "project-one", Name: "Worker", Management: &workerview.Management{Group: "free", CanRetire: true, ChatArchive: "none", Connection: "unknown"}}}}
	c := statusClient(t, "workers?view=free", &reply)
	if got, err := c.WorkersView(t.Context(), client.PageOptions{}, false, "free"); err != nil || len(got.Items) != 1 {
		t.Fatal(got, err)
	}
	if _, err := c.WorkersView(t.Context(), client.PageOptions{}, true, "free"); err == nil {
		t.Fatal("retired view")
	}
	if _, err := statusClient(t, "workers", &reply).Workers(t.Context(), client.PageOptions{}); err == nil {
		t.Fatal("unexpected management fields")
	}
	reply.Items[0].Management.Group = "paused"
	if _, err := c.WorkersView(t.Context(), client.PageOptions{}, false, "free"); err == nil {
		t.Fatal("wrong group")
	}

}
