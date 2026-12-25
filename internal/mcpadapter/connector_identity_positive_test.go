package mcpadapter_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestRemoteConnectorPinnedNativeCreateAndRead(t *testing.T) {
	f, service, _, _, _ := connectorFixture(t)
	bearer := core.NewID("synthetic")
	connectorGrant(t, f, bearer, f.sender, "grant-pinned-fixture", []string{"read", "write"}, 200)
	remote := connectorSDK(t, service, bearer, "2026-07-28")
	var created client.JobReceipt
	decodeResult(t, call(t, remote, "jobs_create", map[string]any{
		"as_worker": f.sender, "title": "Ordinary pinned connector work", "worker_id": f.sender, "idempotency_key": "pinned-fixture-create",
	}), &created)
	if created.ID == "" {
		t.Fatal("ordinary create returned no job")
	}
	var read struct{ ID, Title string }
	decodeResult(t, call(t, remote, "job_read", map[string]any{"job_id": created.ID}), &read)
	if read.ID != created.ID || read.Title != "Ordinary pinned connector work" {
		t.Fatal("ordinary pinned connector read returned a different job")
	}
}

func TestRemoteConnectorPinnedEventTargetSaveAndDelete(t *testing.T) {
	f := mutationFixture(t)
	if err := f.store.EnsureConnectorEventsSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	bearer := core.NewID("synthetic")
	connectorGrant(t, f, bearer, f.sender, "grant-pinned-event-fixture", []string{"read"}, 200)
	request := httptest.NewRequest("POST", "/mcp", nil).WithContext(t.Context())
	request.Header.Set("Authorization", "Bearer "+bearer)
	access, present, err := f.store.AuthenticateConnector(request)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.store.ConnectorEventTarget(t.Context(), present, access.ExpectedIdentity(), f.project, f.sender)
	if err != nil {
		t.Fatal(err)
	}
	sub := core.ConnectorEventSubscription{
		ID: "sub_fixture", CredentialID: target.CredentialID, PrincipalID: target.PrincipalID,
		ProjectID: target.ProjectID, WorkerID: target.WorkerID, Name: "worker.attention",
		Arguments: "{}", CallbackURL: "https://fixture.invalid/events", ExpiresAt: time.Now().Add(time.Hour),
	}
	saved, err := f.store.SaveConnectorEventSubscription(t.Context(), sub, target)
	if err != nil || saved.ID != sub.ID || saved.CredentialID != sub.CredentialID || saved.WorkerID != sub.WorkerID {
		t.Fatal("ordinary subscription failed", err)
	}
	if err := f.store.DeleteConnectorEventSubscriptionForTarget(t.Context(), target, sub.ID); err != nil {
		t.Fatal(err)
	}
	if rows, err := f.store.ConnectorEventSubscriptions(t.Context()); err != nil || len(rows) != 0 {
		t.Fatal("ordinary unsubscribe failed", err)
	}
}

func TestConnectorUnsubscribeUsesSavedWorkerAfterRosterExpansion(t *testing.T) {
	f := mutationFixture(t)
	ctx := t.Context()
	if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	bearer := core.NewID("synthetic")
	grant := connectorGrant(t, f, bearer, f.sender, "grant-unsubscribe-fixture", []string{"read"}, 200)
	request := httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+bearer)
	access, present, err := f.store.AuthenticateConnector(request)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.store.ConnectorEventTarget(ctx, present, access.ExpectedIdentity(), f.project, "")
	if err != nil || target.WorkerID != f.sender {
		t.Fatal("ordinary single-worker selection failed", err)
	}
	save := func(id, callback string) core.ConnectorEventSubscription {
		t.Helper()
		saved, err := f.store.SaveConnectorEventSubscription(ctx, core.ConnectorEventSubscription{
			ID: id, CredentialID: target.CredentialID, PrincipalID: target.PrincipalID,
			ProjectID: target.ProjectID, WorkerID: target.WorkerID, Name: "worker.attention",
			Arguments: "{}", CallbackURL: callback, ExpiresAt: time.Now().Add(time.Hour),
		}, target)
		if err != nil || saved.CreationID == "" {
			t.Fatal("ordinary subscription failed", err)
		}
		return saved
	}
	original := save("sub_ordinary", "https://fixture.invalid/events")
	other := save("sub_other", "https://fixture.invalid/other")
	path := "/api/v1/projects/" + f.project + "/credentials/" + grant["id"].(string) + "/workers"
	connectorNative(t, f, "PUT", path, f.admin, "", "expand-unsubscribe-fixture", map[string]any{
		"expected_worker_ids": []string{f.sender},
		"worker_ids":          []string{f.sender, f.recipient},
	}, 200)
	access, present, err = f.store.AuthenticateConnector(request)
	if err != nil || len(access.Bindings) != 1 || len(access.Bindings[0].Workers) != 2 {
		t.Fatal("ordinary roster expansion failed", err)
	}
	remove := func(worker string, sub core.ConnectorEventSubscription) core.ConnectorEventKey {
		t.Helper()
		got, err := f.store.UnsubscribeConnectorEvent(ctx, present, access.ExpectedIdentity(), f.project, worker, sub.Name, sub.CallbackURL)
		if err != nil {
			t.Fatal("ordinary cancellation failed", err)
		}
		return got
	}
	if got := remove("", original); got != original.Key() {
		t.Fatal("omitted worker did not remove the exact saved creation")
	}
	for _, sub := range []core.ConnectorEventSubscription{original, other} {
		_, found, err := f.store.ConnectorEventPending(ctx, sub.Key())
		if err != nil || found != (sub.Key() == other.Key()) {
			t.Fatalf("unexpected persisted state after unsubscribing: found=%v err=%v", found, err)
		}
	}
	if got := remove("", original); got != (core.ConnectorEventKey{}) {
		t.Fatal("ordinary repeat cancellation should find no remaining match")
	}
	if got := remove(f.sender, other); got != other.Key() {
		t.Fatal("explicit worker did not remove the distinct exact saved creation")
	}
}
