package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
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
		Name: "worker.attention", Arguments: "{}", CallbackURL: "https://fixture.invalid/events", Secret: "first fixture signing key",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	// A new creation cannot inherit another subscription's reminder history.
	sub.LastReminderAt = time.Now().UTC().Add(-2 * time.Hour)
	first, err := f.store.SaveConnectorEventSubscription(ctx, sub, target)
	if !first.LastReminderAt.IsZero() {
		t.Fatal("new subscription inherited the caller's reminder time")
	}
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
	if err != nil || refresh.Key() != first.Key() || refresh.After != nextHead || refresh.DeliveryRevision != first.DeliveryRevision+1 {
		t.Fatalf("refresh: retained creation=%v position=%d err=%v", refresh.Key() == first.Key(), refresh.After, err)
	}
	items, headAtZero, pausedAtZero, err := f.store.ConnectorWorkerAttention(ctx, refresh, 0)
	if err != nil || pausedAtZero || len(items) != 0 || headAtZero != refresh.After {
		t.Fatalf("zero-count ordinary attention changed cursor or authorization: head=%d err=%v", headAtZero, err)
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
	// Put a normal recipient message beyond the first bounded window using
	// only ordinary project APIs, then drain windows without losing it.
	for i := range 513 {
		f.request(t, "POST", "/api/v1/projects/"+f.project+"/jobs", map[string]any{"title": fmt.Sprintf("Ordinary job %d before attention", i), "status": "active"})
	}
	message := f.request(t, "POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.worker, "body": "Ordinary later attention"})
	empty, inspected, _, err := f.store.ConnectorWorkerAttention(ctx, recreated, 100)
	if err != nil || len(empty) != 0 || inspected <= recreated.After {
		t.Fatalf("ordinary empty window did not advance inspected head: count=%d head=%d error=%v", len(empty), inspected, err)
	}
	if ok, err := f.store.AdvanceConnectorEventSubscription(ctx, recreated.Key(), inspected); err != nil || !ok {
		t.Fatalf("empty window cursor did not commit: %v", err)
	}
	foundAttention := false
	for range 8 {
		later, next, _, err := f.store.ConnectorWorkerAttention(ctx, recreated, 100)
		if err != nil || next <= inspected {
			t.Fatalf("bounded ordinary scan did not continue: count=%d head=%d error=%v", len(later), next, err)
		}
		if ok, err := f.store.AdvanceConnectorEventSubscription(ctx, recreated.Key(), next); err != nil || !ok {
			t.Fatalf("next window cursor did not commit: %v", err)
		}
		inspected = next
		if len(later) > 0 {
			if len(later) != 1 || later[0].Kind != "message" || later[0].ID != message["id"] {
				t.Fatalf("bounded ordinary scan lost recipient attention: count=%d", len(later))
			}
			foundAttention = true
			break
		}
	}
	if !foundAttention {
		t.Fatal("later recipient message missing after draining ordinary windows")
	}
	recreated.After = inspected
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
	// Model a previously delivered reminder on this exact creation. The
	// renewal request predates that delivery and must not undo its progress.
	reminder := time.Now().UTC().Add(-time.Minute)
	if _, err := f.store.DB().ExecContext(ctx, `UPDATE connector_event_subscriptions SET last_reminder_at=? WHERE creation_id=?`,
		reminder.Format(time.RFC3339Nano), recreated.CreationID); err != nil {
		t.Fatal(err)
	}
	rotation := recreated
	rotation.Secret = "second fixture signing key"
	rotated, err := f.store.SaveConnectorEventSubscription(ctx, rotation, target)
	if err != nil || rotated.Key() != recreated.Key() || !rotated.ConnectorEventPreviousSigningKeyActive(time.Now()) {
		t.Fatalf("ordinary active signing overlap was not stored: %v", err)
	}
	if !rotated.LastReminderAt.Equal(reminder) {
		t.Fatal("refresh lost the stored reminder time")
	}
	// Collect two ordinary events beyond the existing cursor. The frozen
	// acknowledgment models the first visible item and a trailing suppressed
	// item, which must also advance the examined head.
	appendOrdinary := func(title string) int64 {
		t.Helper()
		f.request(t, "POST", "/api/v1/projects/"+f.project+"/jobs", map[string]any{"title": title, "status": "active"})
		var head int64
		if err := f.store.DB().QueryRowContext(ctx, "SELECT coalesce(max(sequence),0) FROM events WHERE project_id=?", f.project).Scan(&head); err != nil {
			t.Fatal(err)
		}
		return head
	}
	visible := appendOrdinary("Ordinary visible attention")
	through := appendOrdinary("Ordinary trailing suppressed position")
	eventID := fmt.Sprintf("evt_fixture_%d", visible)
	pending := core.ConnectorEventPending{ID: eventID, Body: fmt.Sprintf(`{"eventId":%q,"timestamp":"2026-01-01T00:00:00Z","data":{"messages":1}}`, eventID), Prior: recreated.After, Through: through}
	if ok, err := f.store.StageConnectorEventPending(ctx, recreated.Key(), pending); err != nil || !ok {
		t.Fatalf("stage: found=%v error=%v", ok, err)
	}
	now := time.Now()
	delays := [core.ConnectorEventMaxAttempts - 1]time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}
	if _, state, _, err := f.store.ReserveConnectorEventAttempt(ctx, current, pending, func() time.Time { return now }, delays); err != nil || state != core.ConnectorEventAttemptReady {
		t.Fatalf("ordinary first reservation: state=%v error=%v", state, err)
	}
	// Local positive acknowledgment followed by loss of process before its
	// cursor commit. No sender/receive path is invoked by this fixture.
	latest := appendOrdinary("Ordinary later arrival")
	if latest <= through || through <= visible || visible <= pending.Prior {
		t.Fatal("ordinary fixture did not append ordered positions")
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := core.Open(ctx, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	retainedRotation, ok, err := reopened.ConnectorEventSubscription(ctx, rotated.Key())
	if err != nil || !ok || !retainedRotation.RotatedAt.Equal(rotated.RotatedAt) ||
		!retainedRotation.ConnectorEventPreviousSigningKeyActive(rotated.RotatedAt.Add(24*time.Hour-time.Nanosecond)) ||
		retainedRotation.ConnectorEventPreviousSigningKeyActive(rotated.RotatedAt.Add(24*time.Hour)) {
		t.Fatalf("ordinary reopened signing overlap changed: found=%t err=%v", ok, err)
	}
	if !retainedRotation.LastReminderAt.Equal(reminder) {
		t.Fatal("restart lost the stored reminder time")
	}
	resumed, ok, err := reopened.ConnectorEventPending(ctx, recreated.Key())
	if err != nil || !ok || resumed.ID != pending.ID || resumed.Body != pending.Body || resumed.Through != through || resumed.Prior != pending.Prior || resumed.Attempts != 1 || !resumed.NextAt.Equal(now.Add(delays[0])) {
		t.Fatalf("reopened pending did not preserve its envelope or budget: found=%v error=%v attempts=%d", ok, err, resumed.Attempts)
	}
	if _, state, _, err := reopened.ReserveConnectorEventAttempt(ctx, current, resumed, func() time.Time { return now }, delays); err != nil || state != core.ConnectorEventAttemptWait {
		t.Fatalf("reopened attempt must preserve its due time: state=%v error=%v", state, err)
	}
	if _, state, _, err := reopened.ReserveConnectorEventAttempt(ctx, current, resumed, func() time.Time { return resumed.NextAt }, delays); err != nil || state != core.ConnectorEventAttemptReady {
		t.Fatalf("reopened attempt at its stored due time: state=%v error=%v", state, err)
	}
	// The ordinary subscription ends at its expiry boundary without
	// consuming another attempt, even though a pending envelope still exists.
	if _, state, _, err := reopened.ReserveConnectorEventAttempt(ctx, current, resumed, func() time.Time { return current.ExpiresAt }, delays); err != nil || state != core.ConnectorEventAttemptExpired {
		t.Fatalf("expired subscription consumed a reservation: state=%v error=%v", state, err)
	}
	unchanged, ok, err := reopened.ConnectorEventPending(ctx, recreated.Key())
	if err != nil || !ok || unchanged.Attempts != 2 {
		t.Fatalf("expiry changed the ordinary pending budget: found=%t attempts=%d error=%v", ok, unchanged.Attempts, err)
	}

	// Preserve the in-flight state before settling the original. Backup and
	// inactive restore are local storage operations; no callback is issued.
	bundle, err := Create(ctx, reopened, f.dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "inactive")
	result, err := Restore(ctx, bundle.Path, destination)
	if err != nil || result.State != "inactive" {
		t.Fatalf("ordinary event backup did not restore inactive: state=%q err=%v", result.State, err)
	}
	db, err := openSnapshot(ctx, filepath.Join(destination, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var key core.ConnectorEventKey
	var restored core.ConnectorEventPending
	var due, rotationStamp, reminderStamp string
	var sameCurrentSigningKey, samePreviousSigningKey bool
	if err := db.QueryRowContext(ctx, `SELECT credential_id,id,creation_id,after_sequence,
		pending_id,pending_body,pending_through,pending_attempts,pending_next_at,
		rotated_at,last_reminder_at,secret=?,previous_secret=? FROM connector_event_subscriptions`, rotated.Secret, rotated.PreviousSecret).
		Scan(&key.CredentialID, &key.ID, &key.CreationID, &restored.Prior,
			&restored.ID, &restored.Body, &restored.Through, &restored.Attempts, &due,
			&rotationStamp, &reminderStamp, &sameCurrentSigningKey, &samePreviousSigningKey); err != nil {
		t.Fatal(err)
	}
	if key != recreated.Key() || restored.Prior != pending.Prior || restored.ID != pending.ID ||
		restored.Body != pending.Body || restored.Through != pending.Through ||
		restored.Attempts != unchanged.Attempts || due != unchanged.NextAt.UTC().Format(time.RFC3339Nano) {
		t.Fatal("inactive backup did not preserve the exact in-flight envelope and retry budget")
	}
	if reminderStamp != reminder.Format(time.RFC3339Nano) {
		t.Fatal("inactive backup did not preserve the stored reminder time")
	}
	if !sameCurrentSigningKey || !samePreviousSigningKey || rotationStamp != rotated.RotatedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatal("inactive backup did not preserve the existing signing overlap")
	}

	if ok, err := reopened.SettleConnectorEventPending(ctx, recreated.Key(), resumed); err != nil || !ok {
		t.Fatalf("ordinary acknowledgment settlement: found=%v error=%v", ok, err)
	}
	cleared, ok, err := reopened.ConnectorEventPending(ctx, recreated.Key())
	if err != nil || !ok || cleared.ID != "" || cleared.Prior != through || cleared.Prior >= latest {
		t.Fatalf("settlement did not clear and advance precisely: cleared=%v position=%d error=%v", cleared.ID == "", cleared.Prior, err)
	}
}
