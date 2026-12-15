package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestOAuthRegistrationReclaimsOnlyOldestInactiveClient(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	db := store.DB()
	now := time.Now()
	past := ReceiptTimestamp(now.Add(-time.Hour))
	future := ReceiptTimestamp(now.Add(time.Hour))
	if _, err := db.ExecContext(ctx, `
		INSERT INTO projects(id,name,github_repository_id,repository) VALUES('fixture-project','Fixture',701,'fixture/repo');
		INSERT INTO workers(project_id,id,name) VALUES('fixture-project','fixture-worker','Fixture worker');`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= oauthClientLimit; i++ {
		id := fmt.Sprintf("client-%03d", i)
		created := ReceiptTimestamp(now.Add(time.Duration(i-oauthClientLimit-2) * time.Hour))
		if _, err := db.ExecContext(ctx, `INSERT INTO oauth_clients
			VALUES(?,'','none','Fixture','["https://fixture.example/return"]',?)`, id, created); err != nil {
			t.Fatal(err)
		}
	}
	// Test metadata only: these deterministic digests are never presented as
	// credentials or tokens. The first two clients each have live authority,
	// even though one refresh is expired and another has a dead sibling grant.
	for i, item := range []struct {
		client, refresh, access string
	}{
		{"client-001", past, future},
		{"client-002", past, past},
		{"client-002", future, ""},
		{"client-003", past, past},
	} {
		credential := fmt.Sprintf("credential-fixture-%d", i)
		grant := fmt.Sprintf("grant-fixture-%d", i)
		for _, insert := range []struct {
			sql  string
			args []any
		}{
			{`INSERT INTO credentials VALUES(?,?,?,0,0)`, []any{credential, "principal-" + credential, fmt.Sprintf("%064x", i+1)}},
			{`INSERT INTO grants VALUES(?,'fixture-project',1,0,0)`, []any{credential}},
			{`INSERT INTO connector_credentials VALUES(?,'fixture-project','fixture-worker')`, []any{credential}},
			{`INSERT INTO oauth_grants VALUES(?,?,?,?,'',?,?,?,?,0)`, []any{grant, item.client, credential, fmt.Sprintf("%064x", i+10), past, item.refresh, past, past}},
		} {
			if _, err := db.ExecContext(ctx, insert.sql, insert.args...); err != nil {
				t.Fatal(err)
			}
		}
		if item.access != "" {
			if _, err := db.ExecContext(ctx, `INSERT INTO oauth_access_tokens VALUES(?,?,?)`,
				fmt.Sprintf("%064x", i+20), grant, item.access); err != nil {
				t.Fatal(err)
			}
		}
	}
	registered, _, err := store.RegisterOAuthClient(ctx, "New fixture", "none", []string{"https://fixture.example/return"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.LookupOAuthClient(ctx, registered.ID); err != nil {
		t.Fatal(err)
	}
	var keep, retainedCredentials, closedGrants, oldTokens, audit, count, otherGrants, liveAccess, liveRefresh int
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM oauth_clients WHERE client_id IN('client-001','client-002','client-004')),
		(SELECT count(*) FROM credentials WHERE id='credential-fixture-3' AND revoked=1),
		(SELECT count(*) FROM oauth_grants WHERE client_id='client-003'),
		(SELECT count(*) FROM oauth_access_tokens WHERE grant_id='grant-fixture-3'),
		(SELECT count(*) FROM events WHERE event_type='credentials.revoked' AND resource_id='credential-fixture-3'),
		(SELECT count(*) FROM oauth_clients),
		(SELECT count(*) FROM oauth_grants WHERE client_id IN ('client-001','client-002')),
		(SELECT count(*) FROM oauth_access_tokens a JOIN oauth_grants g ON g.id=a.grant_id
		 JOIN credentials c ON c.id=g.credential_id
		 WHERE g.client_id='client-001' AND g.revoked=0 AND c.revoked=0 AND a.expires_at>?),
		(SELECT count(*) FROM oauth_grants g JOIN credentials c ON c.id=g.credential_id
		 WHERE g.client_id='client-002' AND g.revoked=0 AND c.revoked=0 AND g.refresh_expires_at>?)`,
		ReceiptTimestamp(now), ReceiptTimestamp(now)).
		Scan(&keep, &retainedCredentials, &closedGrants, &oldTokens, &audit, &count, &otherGrants, &liveAccess, &liveRefresh); err != nil {
		t.Fatal(err)
	}
	if keep != 3 || retainedCredentials != 1 || closedGrants != 0 || oldTokens != 0 ||
		audit != 1 || count != oauthClientLimit || otherGrants != 3 {
		t.Fatalf("registration GC: preserved=%d credential=%d grants=%d tokens=%d audit=%d count=%d protectedGrants=%d",
			keep, retainedCredentials, closedGrants, oldTokens, audit, count, otherGrants)
	}
	if liveAccess != 1 || liveRefresh != 1 {
		t.Fatalf("registration reclamation changed protected authority: live access=%d live refresh=%d", liveAccess, liveRefresh)
	}
	var selected string
	if err := db.QueryRowContext(ctx, `SELECT client_id FROM oauth_clients WHERE client_id='client-003'`).Scan(&selected); err != sql.ErrNoRows {
		t.Fatalf("oldest inactive registration survived: %v", err)
	}
}

func TestOAuthRegistrationRetainsAnApprovedInactiveClient(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range oauthClientLimit {
		id := fmt.Sprintf("ordinary-client-%03d", i)
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO oauth_clients
			VALUES(?,'','none','Fixture','["https://fixture.example/return"]',?)`,
			id, ReceiptTimestamp(now.Add(time.Duration(i-oauthClientLimit)*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	const approved = "ordinary-client-000"
	created, _, err := store.RegisterOAuthClient(ctx, "New fixture", "none", []string{"https://fixture.example/return"}, approved)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{approved, created.ID} {
		if _, err := store.LookupOAuthClient(ctx, id); err != nil {
			t.Fatal("approved and newly registered clients should remain:", err)
		}
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM oauth_clients`).Scan(&count); err != nil || count != oauthClientLimit {
		t.Fatal("normal capacity reclamation did not keep the registration bound:", count, err)
	}
}

func TestOAuthAccessLifetimeUsesRemainingWholeSeconds(t *testing.T) {
	start := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	deadline := start.Add(OAuthAccessTTL)
	for _, tc := range []struct {
		now  time.Time
		want int
	}{
		{start, int(OAuthAccessTTL / time.Second)},
		{start.Add(time.Second + time.Millisecond), int(OAuthAccessTTL/time.Second) - 2},
		{deadline.Add(-time.Millisecond), 0},
		{deadline, 0},
	} {
		if got := oauthAccessLifetimeSeconds(deadline, tc.now); got != tc.want {
			t.Errorf("reported lifetime %d seconds, want %d", got, tc.want)
		}
	}
}

func TestOAuthAppWorkerSelectionKeepsLiveGrantAndExpectedSet(t *testing.T) {
	current := OAuthAppProject{Access: "read", WorkerIDs: []string{"worker-b", "worker-a"}}
	for _, tc := range []struct {
		name, access, errorCode string
		expected, requested     []string
		changed                 bool
	}{
		{"same set reordered", "read", "", []string{"worker-a", "worker-b"}, []string{"worker-b", "worker-a"}, false},
		{"normal changed set", "write", "", []string{"worker-a", "worker-b"}, []string{"worker-b"}, true},
		{"stale editor even if requested set is unchanged", "read", "connector_workers_changed", []string{"worker-a"}, []string{"worker-a", "worker-b"}, false},
		{"retained row without active project access", "none", "not_found", []string{"worker-a", "worker-b"}, []string{"worker-b"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current.Access = tc.access
			changed, err := oauthAppWorkerSelectionChange(current, tc.expected, tc.requested)
			var failure *Error
			var code string
			if errors.As(err, &failure) {
				code = failure.Code
			} else if err != nil {
				t.Fatal(err)
			}
			if changed != tc.changed || code != tc.errorCode {
				t.Fatalf("worker selection reported changed=%t, error=%q", changed, code)
			}
		})
	}
}

func TestRetainedProjectWriterCredentialSurvivesOrdinaryOAuthRotation(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	db := store.DB()
	if _, err := db.ExecContext(ctx, `
		INSERT INTO projects(id,name,github_repository_id,repository) VALUES('fixture-project','Fixture',701,'fixture/repo');
		INSERT INTO workers(project_id,id,name) VALUES('fixture-project','fixture-worker','Fixture worker');`); err != nil {
		t.Fatal(err)
	}
	var approver OAuthApprover
	if err := db.QueryRowContext(ctx, `SELECT principal_id,token_sha256 FROM credentials WHERE is_admin=1 AND revoked=0`).
		Scan(&approver.principal, &approver.credentialHash); err != nil {
		t.Fatal(err)
	}
	client, _, err := store.RegisterOAuthClient(ctx, "Fixture", "none", []string{"https://fixture.example/return"})
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{ProjectID: "fixture-project", WorkerID: "fixture-worker"}
	tokens, err := store.IssueOAuthGrant(ctx, approver, client.ID, []OAuthSelection{{ProjectID: scope.ProjectID, WorkerID: scope.WorkerID, Write: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT c.principal_id FROM credentials c JOIN oauth_grants g ON g.credential_id=c.id WHERE g.client_id=?`, client.ID).Scan(&scope.PrincipalID); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("GET", "/fixture", nil)
	request.SetPathValue("project_id", scope.ProjectID)
	request.Header.Set("X-FC-Worker", scope.WorkerID)
	request.Header.Set("Authorization", "Bearer "+tokens.Access)
	boundScope, err := store.Scope(request.WithContext(ctx), "read")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, boundScope, func(ctx context.Context, tx *sql.Tx) error {
		bound, err := IsBoundConnectorWorker(ctx, tx, boundScope)
		if err != nil {
			return err
		}
		if !bound {
			return errors.New("ordinary exact OAuth worker binding was not resolved")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	check := func() {
		t.Helper()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if allowed, err := RetainedProjectWriterCredential(ctx, tx, scope); err != nil || !allowed {
			t.Fatalf("ordinary live OAuth writer not admitted: %v", err)
		}
	}
	check()
	if _, err := store.RefreshOAuthGrant(ctx, client.ID, tokens.Refresh); err != nil {
		t.Fatal(err)
	}
	check()
}
