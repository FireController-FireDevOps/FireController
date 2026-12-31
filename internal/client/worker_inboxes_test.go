package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"testing"
)

func TestWorkerInboxListChecksIdentityAndCounts(t *testing.T) {

	row := client.WorkerInbox{WorkerID: "worker-one", Roles: []string{}, Name: "Coordinator", Messages: 2}
	reply := client.WorkerInboxes{ProjectID: "project-one", Items: []client.WorkerInbox{row}}
	c := statusClient(t, "worker-inboxes", &reply)
	if got, err := c.WorkerInboxes(t.Context()); err != nil || len(got.Items) != 1 {
		t.Fatal(got, err)
	}
	for _, bad := range []client.WorkerInboxes{{ProjectID: "project-two", Items: reply.Items}, {ProjectID: "project-one", Items: []client.WorkerInbox{row, row}}} {
		reply = bad
		if _, err := c.WorkerInboxes(t.Context()); err == nil {
			t.Fatal("invalid inbox list")
		}
	}
	row.Messages = -1
	reply.Items = []client.WorkerInbox{row}
	if _, err := c.WorkerInboxes(t.Context()); err == nil {
		t.Fatal("negative count")
	}

}
