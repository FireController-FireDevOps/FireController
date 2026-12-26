package core_test

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestConnectorSubscriptionRefreshRetainsDeliveryProgress(t *testing.T) {
	f := newAdmissionFixture(t)
	ctx := t.Context()
	if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}

	sub := core.ConnectorEventSubscription{
		ID: "sub_refresh_fixture", ProjectID: f.project, WorkerID: f.worker,
		Name: "worker.attention", Arguments: "{}", CallbackURL: "https://fixture.invalid/events",
		ExpiresAt: time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := f.store.DB().QueryRowContext(ctx, "SELECT id,principal_id FROM credentials WHERE is_admin=1").
		Scan(&sub.CredentialID, &sub.PrincipalID); err != nil {
		t.Fatal(err)
	}
	first, err := f.store.SaveConnectorEventSubscription(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	// A normal local request supplies an actual later project sequence. No
	// dispatcher, subscription watcher, or callback is started by this fixture.
	response := f.request(http.MethodPost, "/api/v1/projects/"+f.project+"/jobs",
		`{"title":"Later ordinary job"}`, []string{"refresh-later-job"}, "")
	if response.Code != http.StatusCreated {
		t.Fatalf("later fixture job: %d %s", response.Code, response.Body.String())
	}
	var cursor int64
	if err := f.store.DB().QueryRowContext(ctx, "SELECT max(sequence) FROM events WHERE project_id=?", f.project).
		Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	if cursor <= 0 || cursor <= first.After {
		t.Fatalf("need ordinary nonzero progress: initial=%d later=%d", first.After, cursor)
	}
	reminder := time.Date(2026, 12, 20, 2, 0, 0, 123456789, time.UTC)
	if err := f.store.AdvanceConnectorEventSubscription(ctx, first.ID, cursor, reminder); err != nil {
		t.Fatal(err)
	}

	// Refresh with the original request's unset progress and a renewed expiry.
	sub.ExpiresAt = sub.ExpiresAt.Add(24 * time.Hour)
	refreshed, err := f.store.SaveConnectorEventSubscription(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	readback, found, err := f.store.ConnectorEventSubscriptionByID(ctx, sub.ID)
	if err != nil || !found {
		t.Fatalf("reload refreshed subscription: found=%v err=%v", found, err)
	}
	for _, check := range []struct {
		source string
		got    core.ConnectorEventSubscription
	}{{"refresh result", refreshed}, {"readback", readback}} {
		got := check.got
		if got.ID != sub.ID || got.CredentialID != sub.CredentialID || got.PrincipalID != sub.PrincipalID ||
			got.ProjectID != sub.ProjectID || got.WorkerID != sub.WorkerID {
			t.Fatalf("%s changed the subscription identity", check.source)
		}
		if got.After != cursor || !got.LastReminderAt.Equal(reminder) || !got.ExpiresAt.Equal(sub.ExpiresAt) {
			t.Fatalf("%s progress: cursor=%d reminder=%s expiry=%s", check.source, got.After, got.LastReminderAt, got.ExpiresAt)
		}
	}
}

func TestConnectorSubscriptionLimitAtCommitAllowsRefresh(t *testing.T) {
	f := newAdmissionFixture(t)
	ctx := t.Context()
	if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	sub := core.ConnectorEventSubscription{ProjectID: f.project, WorkerID: f.worker, Name: "worker.attention", Arguments: "{}"}
	if err := f.store.DB().QueryRowContext(ctx, "SELECT id,principal_id FROM credentials WHERE is_admin=1").Scan(&sub.CredentialID, &sub.PrincipalID); err != nil {
		t.Fatal(err)
	}
	save := func(i int) error {
		sub.ID = fmt.Sprintf("sub_%d", i)
		sub.CallbackURL = fmt.Sprintf("https://fixture.invalid/%d", i)
		_, err := f.store.SaveConnectorEventSubscription(ctx, sub)
		return err
	}
	for i := range 8 {
		if err := save(i); err != nil {
			t.Fatal(err)
		}
	}
	// Two callers that had both counted seven now compete for the last
	// slot. Only the first write can create a new subscription.
	var failure *core.Error
	if err := save(8); !errors.As(err, &failure) || failure.Code != "validation_failed" {
		t.Fatalf("ninth subscription returned %v", err)
	}
	if err := save(0); err != nil {
		t.Fatalf("refresh at capacity: %v", err)
	}
}
