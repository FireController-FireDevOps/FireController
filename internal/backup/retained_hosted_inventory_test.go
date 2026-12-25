package backup

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	sqlite3 "modernc.org/sqlite/lib"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

func TestRetainedHostedReplyAndPrunedSuffixInventory(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if err := reviewexec.ValidateRetainedReviewCatalog(ctx, db, nil); err != nil {
		t.Fatalf("ordinary absent retained review domains: %v", err)
	}
	if err := inbox.ValidateAttentionCatalog(ctx, db, 0); err != nil {
		t.Fatalf("absent optional Attention: %v", err)
	}
	for _, statement := range []string{
		"CREATE TABLE review_operations(id TEXT PRIMARY KEY,channel TEXT,project_id TEXT,pull_number INTEGER,head_sha TEXT,capability_fingerprint TEXT)",
		"CREATE TABLE review_execution_attempts(id TEXT PRIMARY KEY,operation_id TEXT,project_id TEXT,state TEXT)",
		"CREATE TABLE review_hosted_reply_waits(operation_id TEXT, project_id TEXT, attempt_id TEXT, pull_number INTEGER, head_sha TEXT, capability_fingerprint TEXT, generation INTEGER, next_check_at TEXT, deadline_at TEXT, updated_at TEXT)",
		"CREATE TABLE review_hosted_observations(attempt_id TEXT,position INTEGER,PRIMARY KEY(attempt_id,position))",
		"CREATE TABLE review_hosted_observation_prunes(attempt_id TEXT,pruned_through INTEGER,pruned_at TEXT)",
		"INSERT INTO review_operations VALUES('operation','hosted','project',23,'head','capability')",
		"INSERT INTO review_execution_attempts VALUES('attempt','operation','project','held')",
		"INSERT INTO review_hosted_reply_waits VALUES('operation','project','attempt',23,'head','capability',0,'2026-01-01T00:02:00.123456789Z','2026-01-01T00:10:00Z','2026-01-01T00:00:00Z')",
		"INSERT INTO review_hosted_observations VALUES('attempt',2),('attempt',3)",
		"INSERT INTO review_hosted_observation_prunes VALUES('attempt',1,'2026-01-08T00:00:00Z')",
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := validateHostedReplyWaits(ctx, db); err != nil {
		t.Fatalf("ordinary retained wait: %v", err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE review_hosted_reply_waits SET generation=?", reviewexec.MaxRetainedHostedReplyWaitGeneration); err != nil {
		t.Fatal(err)
	}
	if err := validateHostedReplyWaits(ctx, db); err != nil {
		t.Fatalf("terminal generation remains admissible: %v", err)
	}
	if err := prunedHostedObservations(ctx, db); err != nil {
		t.Fatalf("ordinary pruned journal suffix: %v", err)
	}
}

func TestRetainedReviewCanonicalCatalog(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	if err := reviewexec.EnsureRetainedReviewSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	db := f.store.DB()
	versions := make(map[string]int)
	for _, domain := range []string{
		reviewexec.CLICaptureReleaseDomain, reviewexec.HostedCaptureReleaseDomain,
		reviewexec.HostedObservationPruneDomain, reviewexec.HostedReplyWaitDomain,
		reviewexec.HostedUnreadReleaseDomain,
	} {
		var version int
		if err := db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key=?", "schema:"+domain).Scan(&version); err != nil {
			t.Fatal(err)
		}
		if version != reviewexec.RetainedReviewSchemaVersion {
			t.Fatalf("%s: got schema version %d", domain, version)
		}
		versions[domain] = version
	}
	if err := reviewexec.ValidateRetainedReviewCatalog(ctx, db, versions); err != nil {
		t.Fatalf("ordinary initialized retained review catalog: %v", err)
	}
}

func TestRetainedAttentionCanonicalCatalog(t *testing.T) {
	f := newRestoreFixture(t)
	if err := inbox.EnsureAttentionSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := inbox.ValidateAttentionCatalog(t.Context(), f.store.DB(), inbox.AttentionSchemaVersion); err != nil {
		t.Fatalf("ordinary initialized Attention catalog: %v", err)
	}
}

func TestCaptureReleaseLookupDistinguishesMissingFromCanceled(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, ddl := range []string{
		`CREATE TABLE review_cli_capture_releases (attempt_id TEXT PRIMARY KEY REFERENCES review_execution_attempts(id),released_at TEXT NOT NULL)`,
		`CREATE TABLE review_hosted_capture_releases (attempt_id TEXT NOT NULL,capture_sha256 TEXT NOT NULL,released_at TEXT NOT NULL,PRIMARY KEY(attempt_id,capture_sha256),FOREIGN KEY(attempt_id,capture_sha256) REFERENCES review_hosted_observations(attempt_id,capture_sha256))`,
	} {
		if _, err := db.ExecContext(t.Context(), ddl); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, lookup := range []func(captureReleases) (bool, error){
		func(r captureReleases) (bool, error) { return r.cli("ordinary-attempt") },
		func(r captureReleases) (bool, error) { return r.hosted("ordinary-attempt", "ordinary-digest") },
	} {
		r := captureReleases{ctx: t.Context(), db: db, hostedTable: true, cliTable: true}
		if found, err := lookup(r); found || err != nil {
			t.Fatalf("ordinary empty release table lookup: found=%v err=%v", found, err)
		}
		r.ctx = ctx
		found, err := lookup(r)
		if found || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled lookup lost its cause: found=%v err=%v", found, err)
		}
		backupCode(t, retainedReviewInventoryError(t.Context(), err), "backup_unavailable")
	}
}

func TestRetainedReviewInventoryOperationalReadFailure(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cause := coordinationReadFailure(sqlite3.SQLITE_IOERR_READ)
	backupCode(t, validateHostedReplyWaits(t.Context(), schemaReadFailureFixture{db, cause}), "backup_unavailable")
	backupCode(t, retainedReviewInventoryError(t.Context(), cause), "backup_unavailable")
}

func TestRetainedCaptureReferenceUsesArtifactOrRelease(t *testing.T) {
	attempt := "review_attempt_" + strings.Repeat("a", 32)
	digest := strings.Repeat("b", 64)
	capture := "review_capture_" + digest[:32]
	const size = 123
	for _, v := range []struct {
		hosted bool
		path   string
	}{
		{false, "review-captures/" + attempt + ".json"},
		{true, "hosted-review-captures/" + attempt + "-hosted-" + digest + ".json"},
	} {
		refs := map[string]Artifact{v.path: {SHA256: digest, Bytes: size}}
		calls := 0
		lookup := func() (bool, error) { calls++; return true, nil }
		if err := validateCaptureReference(t.Context(), refs, attempt, capture, digest, size, v.hosted, lookup); err != nil || calls != 0 {
			t.Fatalf("matching manifest should not consult release: calls=%d err=%v", calls, err)
		}
		if err := validateCaptureReference(t.Context(), nil, attempt, capture, digest, size, v.hosted, lookup); err != nil || calls != 1 {
			t.Fatalf("absent released artifact should consult release: calls=%d err=%v", calls, err)
		}
	}
}
