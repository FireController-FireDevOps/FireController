package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestConnectorEventsCreationAndRefreshBackup(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	if err := f.store.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	bearer := core.NewID("synthetic")
	digest := sha256.Sum256([]byte(bearer))
	f.request(t, "POST", "/api/v1/projects/"+f.project+"/credentials", map[string]any{
		"token_sha256": hex.EncodeToString(digest[:]), "permissions": []string{"read"}, "connector_worker_id": f.worker,
	})
	request := httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+bearer)
	access, present, err := f.store.AuthenticateConnector(request)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.store.ConnectorEventTarget(ctx, present, access.ExpectedIdentity(), f.project, f.worker)
	if err != nil {
		t.Fatal(err)
	}
	sub := core.ConnectorEventSubscription{
		ID: "sub_fixture", CredentialID: target.CredentialID, PrincipalID: target.PrincipalID, ProjectID: target.ProjectID, WorkerID: target.WorkerID,
		Name: "worker.attention", Arguments: "{}", CallbackURL: "https://fixture.invalid/events",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	first, err := f.store.SaveConnectorEventSubscription(ctx, sub, target)
	var head int64
	if queryErr := f.store.DB().QueryRowContext(ctx, "SELECT coalesce(max(sequence),0) FROM events WHERE project_id=?", f.project).Scan(&head); queryErr != nil {
		t.Fatal(queryErr)
	}
	if err != nil || first.CreationID == "" || first.After != head {
		t.Fatalf("create: creation present=%v position=%d head=%d err=%v", first.CreationID != "", first.After, head, err)
	}
	f.request(t, "POST", "/api/v1/projects/"+f.project+"/jobs", map[string]any{"title": "Ordinary cursor progression", "status": "active"})
	var nextHead int64
	if err := f.store.DB().QueryRowContext(ctx, "SELECT coalesce(max(sequence),0) FROM events WHERE project_id=?", f.project).Scan(&nextHead); err != nil || nextHead <= head {
		t.Fatalf("expected appended ordinary event: head=%d err=%v", nextHead, err)
	}
	if current, err := f.store.AdvanceConnectorEventSubscription(ctx, first.Key(), nextHead); err != nil || !current {
		t.Fatalf("advance current creation: matched=%v err=%v", current, err)
	}
	sub.ExpiresAt = sub.ExpiresAt.Add(time.Hour)
	refresh, err := f.store.SaveConnectorEventSubscription(ctx, sub, target)
	if err != nil || refresh.Key() != first.Key() || refresh.After != nextHead {
		t.Fatalf("refresh: retained creation=%v position=%d err=%v", refresh.Key() == first.Key(), refresh.After, err)
	}
	if err := f.store.DeleteConnectorEventSubscriptionForTarget(ctx, target, sub.ID); err != nil {
		t.Fatal(err)
	}
	recreated, err := f.store.SaveConnectorEventSubscription(ctx, sub, target)
	if err != nil || recreated.ID != first.ID || recreated.CreationID == "" || recreated.Key() == first.Key() || recreated.After != nextHead {
		t.Fatalf("ordinary recreation: retained public ID=%v new creation=%v position=%d err=%v", recreated.ID == first.ID, recreated.CreationID != "" && recreated.Key() != first.Key(), recreated.After, err)
	}
	expiring := sub
	expiring.ExpiresAt = time.Now().Add(-time.Second)
	expired, err := f.store.SaveConnectorEventSubscription(ctx, expiring, target)
	if err != nil || expired.Key() != recreated.Key() {
		t.Fatalf("ordinary expiry retained current creation before restart: matched=%t error=%v", expired.Key() == recreated.Key(), err)
	}
	f.request(t, "POST", "/api/v1/projects/"+f.project+"/jobs", map[string]any{"title": "Ordinary event after subscription expiry", "status": "active"})
	var expiryHead int64
	if err := f.store.DB().QueryRowContext(ctx, "SELECT coalesce(max(sequence),0) FROM events WHERE project_id=?", f.project).Scan(&expiryHead); err != nil || expiryHead <= nextHead {
		t.Fatalf("ordinary event after expiry: head=%d error=%v", expiryHead, err)
	}
	recreated, err = f.store.SaveConnectorEventSubscription(ctx, sub, target)
	if err != nil || recreated.Key() == expired.Key() || recreated.After != expiryHead || recreated.PreviousSecret != "" {
		t.Fatalf("resubscribe after expiry did not start at current head: fresh=%t head=%d error=%v", recreated.Key() != expired.Key(), recreated.After, err)
	}
	current, ok, err := f.store.ConnectorEventSubscription(ctx, recreated.Key())
	if err != nil || !ok {
		t.Fatalf("read current creation: present=%v err=%v", ok, err)
	}
	deliverable, ok, paused, err := f.store.ConnectorEventDelivery(ctx, current)
	if err != nil || !ok || paused || deliverable.Key() != recreated.Key() {
		t.Fatalf("ordinary delivery admission: matched=%v err=%v", ok && deliverable.Key() == recreated.Key(), err)
	}
	base := "/api/v1/projects/" + f.project + "/workers/" + f.worker + "/pause"
	f.request(t, "PUT", base, map[string]any{"expected_revision": 0, "paused": true, "reason": "Ordinary pause"})
	_, ok, paused, err = f.store.ConnectorEventDelivery(ctx, current)
	if err != nil || !ok || !paused {
		t.Fatalf("paused creation: present=%v paused=%v err=%v", ok, paused, err)
	}
	f.request(t, "PUT", base, map[string]any{"expected_revision": 1, "paused": false, "reason": ""})
	_, ok, paused, err = f.store.ConnectorEventDelivery(ctx, current)
	if err != nil || !ok || paused {
		t.Fatalf("resumed creation: present=%v paused=%v err=%v", ok, paused, err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	bundle, err := CreateFromDirectory(ctx, f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	if _, err := Restore(ctx, bundle.Path, destination); err != nil {
		t.Fatal(err)
	}
	db, err := openSnapshot(ctx, filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var key core.ConnectorEventKey
	var after int64
	if err := db.QueryRowContext(ctx, "SELECT credential_id,id,creation_id,after_sequence FROM connector_event_subscriptions").Scan(&key.CredentialID, &key.ID, &key.CreationID, &after); err != nil || key != recreated.Key() || after != expiryHead {
		t.Fatalf("inactive backup did not retain creation and cursor: matched=%v after=%d err=%v", key == recreated.Key(), after, err)
	}
}
