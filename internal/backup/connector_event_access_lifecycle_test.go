package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestConnectorEventsFollowOrdinaryRosterAndProjectWithdrawal(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	project := "/api/v1/projects/" + f.project
	second := f.request(t, "POST", project+"/workers", map[string]any{"name": "Second retained worker"})["id"].(string)
	token := core.NewID("synthetic")
	digest := sha256.Sum256([]byte(token))
	id := f.request(t, "POST", project+"/credentials", map[string]any{
		"token_sha256": hex.EncodeToString(digest[:]), "permissions": []string{"read"}, "connector_worker_id": core.AllWorkers,
	})["id"].(string)
	req := httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	access, bearer, err := f.store.AuthenticateConnector(req)
	if err != nil {
		t.Fatal(err)
	}
	subscribe := func(worker, publicID string) core.ConnectorEventSubscription {
		t.Helper()
		target, err := f.store.ConnectorEventTarget(ctx, bearer, access.ExpectedIdentity(), f.project, worker)
		if err != nil {
			t.Fatal(err)
		}
		witness, err := f.store.InspectConnectorEventSave(ctx, target, publicID)
		if err != nil {
			t.Fatal(err)
		}
		sub, err := f.store.SaveVerifiedConnectorEventSubscription(ctx, core.ConnectorEventSubscription{
			ID: publicID, CredentialID: target.CredentialID, PrincipalID: target.PrincipalID, ProjectID: target.ProjectID, WorkerID: target.WorkerID,
			Name: "worker.attention", Arguments: "{}", CallbackURL: "https://fixture.invalid/events", ExpiresAt: time.Now().Add(time.Hour),
		}, target, witness)
		if err != nil {
			t.Fatal(err)
		}
		return sub
	}
	lost, kept := subscribe(f.worker, "sub_old"), subscribe(second, "sub_kept")
	workerPath := project + "/credentials/" + id + "/workers"
	changeRoster := func(previous, wanted []string) {
		t.Helper()
		f.request(t, "PUT", workerPath, map[string]any{"expected_worker_ids": previous, "worker_ids": wanted})
	}
	checkPresent := func(want core.ConnectorEventSubscription, present bool) {
		t.Helper()
		got, ok, err := f.store.ConnectorEventSubscription(ctx, want.Key())
		if err != nil || ok != present || ok && got.Key() != want.Key() {
			t.Fatalf("unexpected ordinary presence: want=%t got=%t err=%v", present, ok, err)
		}
	}
	changeRoster([]string{core.AllWorkers}, []string{second})
	checkPresent(lost, false)
	checkPresent(kept, true)
	changeRoster([]string{second}, []string{second})
	checkPresent(kept, true)

	f.request(t, "POST", project+"/messages", map[string]any{"recipient_worker_id": f.worker, "body": "Ordinary attention while the worker was not on this roster"})
	changeRoster([]string{second}, []string{core.AllWorkers})
	checkPresent(kept, true)
	fresh := subscribe(f.worker, lost.ID)
	var head int64
	if err := f.store.DB().QueryRowContext(ctx, "SELECT max(sequence) FROM events WHERE project_id=?", f.project).Scan(&head); err != nil || fresh.Key() == lost.Key() || fresh.After != head {
		t.Fatalf("ordinary renewed subscription did not start at the current head: new=%t cursor=%d err=%v", fresh.Key() != lost.Key(), fresh.After, err)
	}
	checkPresent(lost, false)
	if pending, ok, err := f.store.ConnectorEventPending(ctx, fresh.Key()); err != nil || !ok || pending.ID != "" {
		t.Fatalf("ordinary new creation did not start with empty delivery state: found=%t err=%v", ok, err)
	}
	// Two ordinary targets share the same callback. An expired, not yet
	// reclaimed target cannot make cancellation of the live one ambiguous.
	expiringTarget, err := f.store.ConnectorEventTarget(ctx, bearer, access.ExpectedIdentity(), f.project, f.worker)
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(map[string]string{"worker_id": f.worker})
	if err != nil {
		t.Fatal(err)
	}
	fresh.Arguments = string(args)
	refreshed, err := f.store.SaveConnectorEventSubscription(ctx, fresh, expiringTarget)
	if err != nil || refreshed.Key() != fresh.Key() || refreshed.After != fresh.After || refreshed.DeliveryRevision != fresh.DeliveryRevision+1 || refreshed.Arguments != fresh.Arguments {
		t.Fatal("ordinary same-target refresh changed identity or returned unexpected state", err)
	}
	persisted, ok, err := f.store.ConnectorEventSubscription(ctx, fresh.Key())
	if err != nil || !ok || persisted.Arguments != refreshed.Arguments || persisted.DeliveryRevision != refreshed.DeliveryRevision {
		t.Fatal("ordinary refresh arguments differed between result and retained row", err)
	}
	fresh.ExpiresAt = time.Now().Add(-time.Second)
	if _, err := f.store.SaveConnectorEventSubscription(ctx, fresh, expiringTarget); err != nil {
		t.Fatal(err)
	}
	removed, err := f.store.UnsubscribeConnectorEvent(ctx, bearer, access.ExpectedIdentity(), f.project, "", kept.Name, kept.CallbackURL)
	if err != nil || removed != kept.Key() {
		t.Fatalf("normal implicit unsubscribe should select the single live row: matched=%t err=%v", removed == kept.Key(), err)
	}
	checkPresent(kept, false)
	checkPresent(fresh, true)
	f.request(t, "DELETE", project+"/credentials/"+id, nil)
	checkPresent(kept, false)
	checkPresent(fresh, false)
}
