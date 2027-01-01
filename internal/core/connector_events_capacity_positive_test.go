package core_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func connectorEventCapacityFixture(t *testing.T) (*core.Store, core.ConnectorEventTarget) {
	t.Helper()
	ctx := t.Context()
	s, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := jobs.EnsureSchema(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	const token = "synthetic-connector-event-capacity-fixture"
	if err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		sum := sha256.Sum256([]byte(token))
		if _, err := tx.ExecContext(ctx, `INSERT INTO credentials VALUES('connector','connector-principal',?,0,0)`, hex.EncodeToString(sum[:])); err != nil {
			return err
		}
		for _, statement := range []string{
			`INSERT INTO projects VALUES('project-00','Fixture',1,'synthetic/fixture')`,
			`INSERT INTO project_handles VALUES('project-00','project-00')`,
			`INSERT INTO workers VALUES('project-00','worker','Worker')`,
			`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('connector','project-00',1,0,0)`,
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return core.BindConnectorCredential(ctx, tx, "connector", "project-00", "worker")
	}); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/mcp", nil).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+token)
	access, present, err := s.AuthenticateConnector(request)
	if err != nil {
		t.Fatal(err)
	}
	target, err := s.ConnectorEventTarget(ctx, present, access.ExpectedIdentity(), "project-00", "worker")
	if err != nil {
		t.Fatal(err)
	}
	return s, target
}

func TestConnectorEventCapacityAllowsOrdinaryRefreshAndReadsActiveWorker(t *testing.T) {
	ctx := t.Context()
	s, target := connectorEventCapacityFixture(t)
	expires := time.Now().UTC().Add(time.Hour)
	var first, competing core.ConnectorEventSubscription
	for i := range 8 {
		sub := core.ConnectorEventSubscription{
			ID: core.NewID("sub"), CredentialID: target.CredentialID, PrincipalID: target.PrincipalID,
			ProjectID: target.ProjectID, WorkerID: target.WorkerID, Name: "worker.attention",
			Arguments:   `{"project":"project-00","worker_id":"worker"}`,
			CallbackURL: fmt.Sprintf("https://callback.example.test/fixture/%d", i),
			Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=", ExpiresAt: expires,
		}
		if err := s.CheckConnectorEventSubscriptionCapacity(ctx, sub.CredentialID, sub.ID); err != nil {
			t.Fatal(err)
		}
		if i == 7 {
			// Two different callbacks see the final slot before either commits.
			competing = sub
			competing.ID = core.NewID("sub")
			competing.CallbackURL += "/other"
			if err := s.CheckConnectorEventSubscriptionCapacity(ctx, competing.CredentialID, competing.ID); err != nil {
				t.Fatal(err)
			}
		}
		saved, err := s.SaveConnectorEventSubscription(ctx, sub, target)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = saved
		}
	}
	var failure *core.Error
	if _, err := s.SaveConnectorEventSubscription(ctx, competing, target); !errors.As(err, &failure) || failure.Code != "validation_failed" {
		t.Fatalf("ninth subscription at commit: %v", err)
	}
	// Model normal progress over an unrelated project event with no webhook.
	var consumed int64
	if err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		consumed, err = core.AppendEventSequence(ctx, tx, core.Scope{ProjectID: first.ProjectID, PrincipalID: first.PrincipalID},
			"projects.created", first.ProjectID, 1, map[string]string{"id": first.ProjectID})
		return err
	}); err != nil || consumed <= first.After || consumed == 0 {
		t.Fatalf("ordinary event did not advance the available position: %v", err)
	}
	if advanced, err := s.AdvanceConnectorEventSubscription(ctx, first.Key(), consumed); err != nil || !advanced {
		t.Fatalf("could not advance the original delivery position: %v", err)
	}
	renewal := first
	renewal.ExpiresAt = expires.Add(time.Hour)
	if err := s.CheckConnectorEventSubscriptionCapacity(ctx, renewal.CredentialID, renewal.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := s.SaveConnectorEventSubscription(ctx, renewal, target)
	if err != nil || saved.ID != first.ID || saved.After != consumed || !saved.ExpiresAt.Equal(renewal.ExpiresAt) {
		t.Fatalf("ordinary refresh did not preserve identity and progress: %v", err)
	}
	persisted, found, err := s.ConnectorEventSubscription(ctx, first.Key())
	if err != nil || !found || persisted.Key() != first.Key() || persisted.After != consumed || !persisted.ExpiresAt.Equal(renewal.ExpiresAt) {
		t.Fatalf("stored refresh did not preserve identity and progress or renew expiry: found=%t, error=%v", found, err)
	}
	if paused, err := s.ConnectorEventWorkerPaused(ctx, persisted); err != nil || paused {
		t.Fatalf("current authorized worker state: paused=%t, error=%v", paused, err)
	}
	if items, _, paused, err := s.ConnectorWorkerAttention(ctx, persisted, 10); err != nil || paused || len(items) != 0 {
		t.Fatalf("ordinary empty attention read: items=%d, paused=%t, error=%v", len(items), paused, err)
	}
	// Expiry alone frees a slot, even before an idle dispatcher sees it.
	expiring := persisted
	expiring.ExpiresAt = time.Now().Add(-time.Second)
	if expired, err := s.SaveConnectorEventSubscription(ctx, expiring, target); err != nil || expired.Key() != persisted.Key() {
		t.Fatalf("ordinary lapse fixture did not retain the old row: %v", err)
	}
	if live, err := s.AdvanceConnectorEventSubscription(ctx, expiring.Key(), consumed+1); live || !errors.Is(err, core.ErrConnectorEventAdvanceExpired) {
		t.Fatalf("ordinary expiry was not distinguished from a live cursor: %t, %v", live, err)
	}
	if row, found, err := s.ConnectorEventSubscription(ctx, expiring.Key()); err != nil || !found || row.After != consumed {
		t.Fatal("a lapsed creation changed position before its ordinary cleanup", err)
	}
	replacement := persisted
	replacement.ID = core.NewID("sub")
	replacement.CallbackURL = "https://callback.example.test/fixture/replacement"
	if err := s.CheckConnectorEventSubscriptionCapacity(ctx, replacement.CredentialID, replacement.ID); err != nil {
		t.Fatalf("expired creation counted against early capacity: %v", err)
	}
	if saved, err := s.SaveConnectorEventSubscription(ctx, replacement, target); err != nil || saved.CreationID == "" {
		t.Fatalf("ordinary new subscription could not reclaim expired capacity: %v", err)
	}
	if _, present, err := s.ConnectorEventSubscription(ctx, persisted.Key()); err != nil || present {
		t.Fatalf("already-expired creation was not reclaimed: %v", err)
	}

	hints, release, err := s.WatchConnectorWorker(persisted.PrincipalID, persisted.ProjectID, persisted.WorkerID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE grants SET can_read=0 WHERE credential_id=? AND project_id=?`, target.CredentialID, target.ProjectID); err != nil {
			return err
		}
		if err := core.RetireLostConnectorEventSubscriptions(ctx, tx, target.CredentialID, target.ProjectID); err != nil {
			return err
		}
		select {
		case <-hints:
			return errors.New("worker hint published before commit")
		default:
			return nil
		}
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hints:
	default:
		t.Fatal("ordinary committed removal did not wake the worker watcher")
	}
	if existing, err := s.ConnectorEventSubscriptions(ctx); err != nil || len(existing) != 0 {
		t.Fatalf("ordinary committed removal retained subscriptions: %d, %v", len(existing), err)
	}

}

func TestConnectorEventRenewalAfterOrdinaryExpiredCreationCleanup(t *testing.T) {
	ctx := t.Context()
	s, target := connectorEventCapacityFixture(t)
	sub := core.ConnectorEventSubscription{
		ID: core.NewID("sub"), CredentialID: target.CredentialID, PrincipalID: target.PrincipalID,
		ProjectID: target.ProjectID, WorkerID: target.WorkerID, Name: "worker.attention",
		Arguments:   `{"project":"project-00","worker_id":"worker"}`,
		CallbackURL: "https://callback.example.test/fixture",
		Secret:      "whsec_MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		ExpiresAt:   time.Now().Add(-time.Second),
	}
	original, err := s.SaveConnectorEventSubscription(ctx, sub, target)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := s.InspectConnectorEventSave(ctx, target, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if removed, err := s.DropConnectorEventSubscription(ctx, original.Key(), core.ConnectorEventExpired, time.Now()); err != nil || !removed {
		t.Fatalf("ordinary expiry cleanup did not remove creation: %t, %v", removed, err)
	}
	var head int64
	if err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		head, err = core.AppendEventSequence(ctx, tx, core.Scope{ProjectID: sub.ProjectID, PrincipalID: sub.PrincipalID}, "projects.created", sub.ProjectID, 1, map[string]string{"id": sub.ProjectID})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sub.ExpiresAt = time.Now().Add(time.Hour)
	saved, err := s.SaveVerifiedConnectorEventSubscription(ctx, sub, target, witness)
	if err != nil || saved.ID != original.ID || saved.CreationID == original.CreationID || saved.DeliveryRevision != 1 || saved.After != head {
		t.Fatalf("renewed expired creation did not start fresh at the project head: %v", err)
	}
}
