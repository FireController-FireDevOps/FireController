package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func staticNamedCIWatchFixture(t *testing.T) (*Store, string, NamedCIWatchIdentity, string) {
	t.Helper()
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.writer.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('p','Project',17,'owner/repo'),('q','Other',18,'owner/other')`)
	exec(`INSERT INTO workers(project_id,id,name) VALUES('p','worker','Worker'),('p','other','Other worker'),('q','worker','Worker')`)
	exec(`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES
 ('credential','principal','unused-test-field-one',0,0),('replacement','replacement-principal','unused-test-field-two',0,0)`)
	exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES ('credential','p',1,1),('credential','q',1,1),('replacement','p',1,1)`)
	exec(`INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES
 ('credential','p','worker'),('credential','q','worker'),('replacement','p','worker')`)
	const id = "ci_watch_00000000000000000000000000000001"
	now := time.Now()
	facts := NamedCIWatchIdentity{
		Repository: "owner/repo", HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), MergeSHA: strings.Repeat("c", 40),
		BaseRef: "develop", GateRef: "main", JobName: "Lint", CheckName: "checks / Lint",
		RepositoryID: 17, PullNumber: 10, WorkflowID: 11, RunID: 12, Attempt: 2, JobID: 13, CheckRunID: 14, CheckSuiteID: 15, CheckAppID: 16, AccountID: 18,
	}
	data, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	expiration := ReceiptTimestamp(now.Add(time.Hour))
	exec(`INSERT INTO named_ci_watches VALUES(?,?,'p','worker','credential',?,?,NULL)`, id, store.instanceID, string(data), expiration)
	return store, id, facts, expiration
}

func TestNamedCIWatchStaticAuthority(t *testing.T) {
	ctx := context.Background()
	store, id, facts, expiration := staticNamedCIWatchFixture(t)
	now := time.Now()
	w, err := store.readStaticNamedCIWatch(ctx, id)
	if err != nil || w.id != id || w.project != "p" || w.worker != "worker" || w.credential != "credential" ||
		w.principal != "principal" || w.instance != store.instanceID || w.identity != facts || w.expiresAt != expiration {
		t.Fatalf("valid static authority denied or rebound: %v", err)
	}
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return store.revalidateStaticNamedCIWatch(ctx, tx, w, now, nil)
	}); err != nil {
		t.Fatal(err)
	}

	const oauthClient = `INSERT INTO oauth_clients VALUES('fake-client','','none','Fake','[]','')`
	const oauthGrant = `INSERT INTO oauth_grants VALUES('fake-grant','fake-client','credential','unused-fake-refresh','','','','','',?)`
	for _, tc := range []struct {
		name, query string
		args        []any
		canRead     bool // A new preflight may pass, but the original witness must still fail.
	}{
		{"instance rotated", `UPDATE named_ci_watches SET instance_id='old'`, nil, false},
		{"original credential revoked", `UPDATE credentials SET revoked=1 WHERE id='credential'`, nil, false},
		{"replacement credential", `UPDATE named_ci_watches SET credential_id='replacement'`, nil, true},
		{"project replaced", `UPDATE named_ci_watches SET project_id='q',identity_json=json_set(identity_json,'$.RepositoryID',18,'$.Repository','owner/other')`, nil, true},
		{"worker unbound", `UPDATE named_ci_watches SET worker_id='other'`, nil, false},
		{"principal moved", `UPDATE credentials SET principal_id='new-principal' WHERE id='credential'`, nil, true},
		{"admin refused", `UPDATE credentials SET is_admin=1 WHERE id='credential'`, nil, false},
		{"non-connector refused", `DELETE FROM connector_credentials WHERE credential_id='credential'`, nil, false},
		{"write withdrawn", `UPDATE grants SET can_write=0 WHERE credential_id='credential' AND project_id='p'`, nil, false},
		{"read withdrawn", `UPDATE grants SET can_read=0 WHERE credential_id='credential' AND project_id='p'`, nil, false},
		{"paused", `INSERT INTO worker_pause_state VALUES('p','worker',1,1,'test')`, nil, false},
		{"pause revision moved", `INSERT INTO worker_pause_state VALUES('p','worker',2,0,'')`, nil, true},
		{"retired", `INSERT INTO worker_retirements VALUES('p','worker','test','fixture')`, nil, false},
		{"archived", `INSERT INTO project_archives VALUES('p','test','fixture')`, nil, false},
		{"same name changed repo ID", `UPDATE projects SET github_repository_id=170 WHERE id='p'`, nil, false},
		{"same ID changed repo name", `UPDATE projects SET repository='moved/repo' WHERE id='p'`, nil, false},
		{"settled", `UPDATE named_ci_watches SET settled_at=?`, []any{ReceiptTimestamp(now)}, false},
		{"expired at equality", `UPDATE named_ci_watches SET expires_at=?`, []any{ReceiptTimestamp(now)}, false},
		{"malformed expires", `UPDATE named_ci_watches SET expires_at='zzz'`, nil, false},
		{"changed expiry", `UPDATE named_ci_watches SET expires_at=?`, []any{ReceiptTimestamp(now.Add(2 * time.Hour))}, true},
		{"changed proof identity", `UPDATE named_ci_watches SET identity_json=json_set(identity_json,'$.Attempt',3)`, nil, true},
		{"active OAuth without tokens", oauthClient + "; " + oauthGrant, []any{0}, false},
		{"revoked OAuth without tokens", oauthClient + "; " + oauthGrant, []any{1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rollback := errors.New("inert uncommitted authority change")
			err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, tc.query, tc.args...); err != nil {
					return err
				}
				if _, err := store.loadStaticNamedCIWatch(ctx, tx, id, now); (err == nil) != tc.canRead {
					t.Errorf("new preflight allowed=%t want=%t (err=%v)", err == nil, tc.canRead, err)
				}
				if err := store.revalidateStaticNamedCIWatch(ctx, tx, w, now, nil); err == nil {
					t.Error("changed authority accepted for original watch")
				}
				return rollback
			})
			if !errors.Is(err, rollback) {
				t.Fatal(err)
			}
		})
	}
	if _, err := store.readStaticNamedCIWatch(ctx, "not-a-watch"); err == nil {
		t.Fatal("invalid ID accepted")
	}
}
