package core

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNamedCIWatchPersistence(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "db")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.writer.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('project','Project',17,'owner/repo')`)
	exec(`INSERT INTO workers(project_id,id,name) VALUES('project','worker','Worker'),('project','other','Other')`)
	exec(`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES('cred','principal','test-hash',1,0),('other-cred','other-principal','other-hash',1,0)`)
	exec(`CREATE TABLE watch_test_inbox(id TEXT PRIMARY KEY)`)
	scope := Scope{ProjectID: "project", WorkerID: "worker", PrincipalID: "principal", tokenHash: "test-hash", instanceID: s.instanceID}
	getFacts := func() NamedCIWatchIdentity {
		return NamedCIWatchIdentity{
			Repository: "owner/repo", HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), MergeSHA: strings.Repeat("c", 40),
			BaseRef: "develop", GateRef: "main", JobName: "Lint", CheckName: "checks / Lint",
			RepositoryID: 17, PullNumber: 10, WorkflowID: 11, RunID: 12, Attempt: 2, JobID: 13, CheckRunID: 14, CheckSuiteID: 15, CheckAppID: 16, AccountID: 18,
		}
	}
	facts := getFacts()
	w, err := s.StartNamedCIWatch(ctx, scope, "start", facts, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := s.StartNamedCIWatch(ctx, scope, "start", facts, time.Hour)
	if err != nil || repeated.ID != w.ID || repeated.ExpiresAt != w.ExpiresAt {
		t.Fatalf("start replay: %+v, %v", repeated, err)
	}
	otherWorker := scope
	otherWorker.WorkerID = "other"
	if _, err = s.ReadNamedCIWatch(ctx, otherWorker, w.ID); err == nil {
		t.Fatal("different worker read original watch")
	}
	otherCredential := scope
	otherCredential.PrincipalID = "other-principal"
	otherCredential.tokenHash = "other-hash"
	if _, err = s.ReadNamedCIWatch(ctx, otherCredential, w.ID); err == nil {
		t.Fatal("different credential read original watch")
	}
	mutateInbox := func(ctx context.Context, tx *sql.Tx, w NamedCIWatch) error {
		if w.SettledAt == nil {
			t.Error("notification lacks settlement")
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO watch_test_inbox(id) VALUES(?)`, w.ID)
		return err
	}
	mismatch := facts
	mismatch.Attempt++
	if _, err = s.SettleNamedCIWatch(ctx, scope, "bad-proof", w.ID, mismatch, mutateInbox); err == nil {
		t.Fatal("changed proof was accepted")
	}
	callbackFailed := errors.New("inert callback failure")
	failAfterNotify := func(ctx context.Context, tx *sql.Tx, w NamedCIWatch) error {
		if err := mutateInbox(ctx, tx, w); err != nil {
			return err
		}
		return callbackFailed
	}
	if _, err = s.SettleNamedCIWatch(ctx, scope, "retry", w.ID, facts, failAfterNotify); !errors.Is(err, callbackFailed) {
		t.Fatalf("failed notify: %v", err)
	}
	if state, err := s.ReadNamedCIWatch(ctx, scope, w.ID); err != nil || state.SettledAt != nil {
		t.Fatalf("rollback: %+v, %v", state, err)
	}
	for _, key := range []string{"retry", "retry", "new-key"} {
		if state, err := s.SettleNamedCIWatch(ctx, scope, key, w.ID, facts, mutateInbox); err != nil || state.SettledAt == nil {
			t.Fatalf("settle: %+v, %v", state, err)
		}
	}
	var n int
	if err = s.DB().QueryRowContext(ctx, `SELECT count(*) FROM watch_test_inbox`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("settlement count %d, %v", n, err)
	}
	old, err := s.StartNamedCIWatch(ctx, scope, "to-expire", facts, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE named_ci_watches SET expires_at=? WHERE id=?`, ReceiptTimestamp(time.Now().Add(-time.Second)), old.ID)
	if _, err = s.ReadNamedCIWatch(ctx, scope, old.ID); err == nil {
		t.Fatal("expired read")
	}
	if _, err = s.StartNamedCIWatch(ctx, scope, "to-expire", facts, time.Hour); err == nil {
		t.Fatal("expired start replay")
	}
	if _, err = s.SettleNamedCIWatch(ctx, scope, "expired", old.ID, facts, mutateInbox); err == nil {
		t.Fatal("expired settle")
	}
	exec(`UPDATE credentials SET revoked=1 WHERE id='cred'`)
	if _, err = s.SettleNamedCIWatch(ctx, scope, "retry", w.ID, facts, mutateInbox); err == nil {
		t.Fatal("revoked credential replay")
	}
	exec(`UPDATE credentials SET revoked=0 WHERE id='cred'`)
	exec(`UPDATE metadata SET value='new-test-instance' WHERE key='instance_id'`)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	refreshed := scope
	refreshed.instanceID = s.instanceID
	if _, err = s.ReadNamedCIWatch(ctx, refreshed, w.ID); err == nil {
		t.Fatal("restored instance read stale watch")
	}
	if _, err = s.SettleNamedCIWatch(ctx, refreshed, "retry", w.ID, facts, mutateInbox); err == nil {
		t.Fatal("restored instance reused stale settlement")
	}
}
