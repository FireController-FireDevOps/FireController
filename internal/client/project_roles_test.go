package client_test

import (
	"context"
	"database/sql"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

func TestIndirectReceiptPreservesRetainedWorker(t *testing.T) {
	f := newMutationFixture(t, inbox.EnsureRolesSchema)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	worker := "retained%worker"
	if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, worker, "Retained worker"); err != nil {
		t.Fatal(err)
	}
	job := f.call(t, http.MethodPost, "/api/v1/projects/"+f.project+"/jobs", f.admin, f.sender, map[string]string{"title": "Retained recipient", "worker_id": worker})
	address := "job:" + job["id"].(string)
	first, err := c.SendMessage(t.Context(), "job-send", client.SendMessageRequest{RecipientWorkerID: address, Body: "Original delivery"})
	if err != nil || first.RecipientWorkerID != worker {
		t.Fatal(first, err)
	}
	f.call(t, http.MethodPatch, "/api/v1/projects/"+f.project+"/jobs/"+job["id"].(string), f.admin, f.sender, map[string]any{"expected_revision": 1, "worker_id": f.sender})
	replay, err := c.SendMessage(t.Context(), "job-send", client.SendMessageRequest{RecipientWorkerID: address, Body: "Original delivery"})
	if err != nil || replay != first {
		t.Fatal(replay, err)
	}
	// A missing resolved identity in a real indirect receipt is not a legacy
	// direct send. Corrupt the fixture's receipt only; replay must refuse.
	if _, err := f.store.DB().Exec("UPDATE receipts SET response_json=json_remove(response_json,'$.recipient_worker_id') WHERE operation='messages.send' AND key='job-send'"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendMessage(t.Context(), "job-send", client.SendMessageRequest{RecipientWorkerID: address, Body: "Original delivery"}); err == nil {
		t.Fatal("accepted malformed indirect receipt")
	}
}

func TestRoleReadbackPreservesRetainedWorker(t *testing.T) {
	f := newMutationFixture(t, inbox.EnsureRolesSchema)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	worker := "retained%worker"
	if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, worker, "Retained worker"); err != nil {
		t.Fatal(err)
	}
	f.call(t, http.MethodPut, "/api/v1/projects/"+f.project+"/roles/coordinator", f.admin, f.sender, map[string]any{"expected_revision": 0, "worker_id": worker})
	roles, err := c.ProjectRoles(t.Context())
	if err != nil || len(roles.Items) != 1 || roles.Items[0].WorkerID != worker {
		t.Fatal(roles, err)
	}
	history, err := c.ProjectRoleHistory(t.Context(), "coordinator", client.PageOptions{})
	if err != nil || len(history.Items) != 1 || history.Items[0].WorkerID != worker {
		t.Fatal(history, err)
	}
	role, err := c.SetProjectRole(t.Context(), "typed-set", "other", client.SetProjectRoleRequest{WorkerID: worker})
	if err != nil || role.WorkerID != worker {
		t.Fatal(role, err)
	}
}

func TestLegacyPrefixedDirectReceiptRecoveryDoesNotRedeliver(t *testing.T) {
	f := newMutationFixture(t, inbox.EnsureRolesSchema)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	for _, worker := range []string{"role:contact", "job:original", "job:", "job:.", "job:.."} {
		t.Run(worker, func(t *testing.T) {
			if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, worker, worker); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+f.project+"/messages", nil)
			r.SetPathValue("project_id", f.project)
			r.Header.Set("Authorization", "Bearer "+f.admin)
			r.Header.Set("X-FC-Instance", f.store.InstanceID())
			r.Header.Set("X-FC-Worker", f.sender)
			scope, err := f.store.Scope(r, "write")
			if err != nil {
				t.Fatal(err)
			}
			request := client.SendMessageRequest{RecipientWorkerID: worker, Body: "Historical direct delivery"}
			key := "legacy-" + worker
			id, conversation := core.NewID("msg"), core.NewID("conv")
			// Model the pre-addressing send's exact existing request, persisted
			// message and receipt; no new role/job recipient is consulted.
			_, err = f.store.Mutate(t.Context(), scope, core.Mutation{Operation: "messages.send", Target: "collection", Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
				if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES(?,?,?)", f.project, conversation, id); err != nil {
					return nil, err
				}
				var sequence int64
				if err := tx.QueryRowContext(ctx, "INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,body,created_at) VALUES(?,?,?,?,?,?,'2026-12-05T00:00:00Z') RETURNING sequence", f.project, id, conversation, f.sender, worker, request.Body).Scan(&sequence); err != nil {
					return nil, err
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_recipient_state(project_id,message_id,worker_id) VALUES(?,?,?)", f.project, id, worker); err != nil {
					return nil, err
				}
				sent, err := core.AppendEventSequence(ctx, tx, scope, "message.sent", id, 1, map[string]string{"conversation_id": conversation, "sender_worker_id": f.sender, "recipient_worker_id": worker})
				if err != nil {
					return nil, err
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_worker_creation(message_sequence,sent_sequence) VALUES(?,?)", sequence, sent); err != nil {
					return nil, err
				}
				return client.MessageReceipt{ID: id, ConversationID: conversation, Outcome: "sent"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			count := f.eventCount(t)
			replay, err := c.SendMessage(t.Context(), key, request)
			if err != nil || replay.ID != id || replay.ConversationID != conversation || replay.RecipientWorkerID != worker || f.eventCount(t) != count {
				t.Fatal(replay, err)
			}
			_, err = c.SendMessage(t.Context(), "fresh-"+worker, request)
			checkError(t, err, "ambiguous_recipient")
			if f.eventCount(t) != count {
				t.Fatal("fresh ambiguous address delivered again")
			}
		})
	}
}

func TestIndirectDeliveryReadersPreserveExactRetainedRecipient(t *testing.T) {
	f := newMutationFixture(t, inbox.EnsureRolesSchema)
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	for _, sample := range []struct{ name, id string }{
		{"opaque", "retained%worker"}, {"byte-bound", strings.Repeat("é", 128)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			worker := sample.id
			if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.project, worker, sample.name); err != nil {
				t.Fatal(err)
			}
			job := f.call(t, http.MethodPost, "/api/v1/projects/"+f.project+"/jobs", f.admin, f.sender, map[string]string{"title": sample.name, "worker_id": worker})
			jobID := job["id"].(string)
			request := client.SendMessageRequest{RecipientWorkerID: "job:" + jobID, Body: "Exact retained delivery"}
			first, err := c.SendMessage(t.Context(), "send-"+sample.name, request)
			if err != nil || first.RecipientWorkerID != worker {
				t.Fatal(first, err)
			}
			f.call(t, http.MethodPatch, "/api/v1/projects/"+f.project+"/jobs/"+jobID, f.admin, f.sender, map[string]any{"expected_revision": 1, "worker_id": f.sender})
			replay, err := c.SendMessage(t.Context(), "send-"+sample.name, request)
			if err != nil || replay != first {
				t.Fatal(replay, err)
			}
			t.Run("conversation", func(t *testing.T) {
				thread, err := c.Conversation(t.Context(), first.ConversationID, client.PageOptions{})
				if err != nil || len(thread.Items) != 1 || thread.Items[0].ID != first.ID || thread.Items[0].RecipientWorkerID != worker || thread.Items[0].SenderWorkerID != f.sender || thread.Items[0].Body != request.Body {
					t.Fatal(thread, err)
				}
			})
			t.Run("delivery", func(t *testing.T) {
				delivery, err := c.MessageDelivery(t.Context(), first.ID)
				if err != nil || delivery.ID != first.ID || delivery.RecipientWorkerID != worker || delivery.SenderWorkerID != f.sender || delivery.ReceiptRevision != 1 {
					t.Fatal(delivery, err)
				}
			})
		})
	}
}
