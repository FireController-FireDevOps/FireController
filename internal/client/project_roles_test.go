package client_test

import (
	"github.com/benhook1013/FireController/internal/client"
	"github.com/benhook1013/FireController/internal/inbox"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestTypedProjectRolesAndBriefAgainstNativeRoutes(t *testing.T) {
	f := newMutationFixture(t, inbox.EnsureRolesSchema)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	req := client.ReplaceRoleBriefRequest{ExpectedRevision: 0, Body: "Exact\n\tbrief"}
	result, err := c.ReplaceRoleBrief(t.Context(), "role-brief", req, f.recipient)
	if err != nil || result.ID != f.recipient || result.Revision != 1 {
		t.Fatal(result, err)
	}
	brief, err := c.RoleBrief(t.Context(), f.recipient)
	if err != nil || brief.Body != req.Body || brief.Revision != 1 {
		t.Fatal(brief, err)
	}
	own, err := c.RoleBrief(t.Context())
	if err != nil || own.WorkerID != f.sender || own.Revision != 0 {
		t.Fatal(own, err)
	}
	role, err := c.SetProjectRole(t.Context(), "set-contact", "contact", client.SetProjectRoleRequest{WorkerID: f.recipient})
	if err != nil || role.WorkerID != f.recipient {
		t.Fatal(role, err)
	}
	first, err := c.SendMessage(t.Context(), "message-key", client.SendMessageRequest{RecipientWorkerID: "role:contact", Body: "Test"})
	if err != nil || first.RecipientWorkerID != f.recipient {
		t.Fatal(first, err)
	}
	_, err = c.SetProjectRole(t.Context(), "move-contact", "contact", client.SetProjectRoleRequest{ExpectedRevision: 1, WorkerID: f.sender})
	if err != nil {
		t.Fatal(err)
	}
	replay, err := c.SendMessage(t.Context(), "message-key", client.SendMessageRequest{RecipientWorkerID: "role:contact", Body: "Test"})
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal(replay, err)
	}
	roles, err := c.ProjectRoles(t.Context())
	if err != nil || len(roles.Items) != 1 || roles.Items[0].WorkerID != f.sender {
		t.Fatal(roles, err)
	}
	page, err := c.ProjectRoleHistory(t.Context(), "contact", client.PageOptions{Limit: 1})
	if err != nil || !page.HasMore || len(page.Items) != 1 || page.Items[0].Revision != 2 {
		t.Fatal(page, err)
	}
	next, err := c.ProjectRoleHistory(t.Context(), "contact", client.PageOptions{Limit: 1, Cursor: page.Cursor})
	if err != nil || next.HasMore || len(next.Items) != 1 || next.Items[0].Revision != 1 {
		t.Fatal(next, err)
	}
}
