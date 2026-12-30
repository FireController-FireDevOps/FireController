package reviewprovider_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestNamedRuntimeEnrollmentSettlementEndToEnd(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = inbox.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error { _, err := tx.ExecContext(ctx, q, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	const token = "synthetic-named-ci-static-credential"
	const project = "fixture"
	const worker = "worker"
	const credential = "fixture-credential"
	exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES('fixture','Fixture',20,'owner/repo')`)
	exec(`INSERT INTO workers(project_id,id,name) VALUES('fixture','worker','Worker')`)
	sum := sha256.Sum256([]byte(token))
	exec(`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES('fixture-credential','fixture-principal',?,0,0)`, hex.EncodeToString(sum[:]))
	exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('fixture-credential','fixture',1,1)`)
	exec(`INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES('fixture-credential','fixture','worker')`)
	exec(`INSERT INTO review_execution_config VALUES('fixture',1,'{"capability_id":"fixture-reader","expected_revision":0,"mode":"independent","queue":[],"channels":["cli"],"paused":false}')`)
	reader, state, calls := reviewprovider.NamedRuntimeFixture(t)
	capability := reviewexec.Capability{ID: "fixture-reader", Provider: "coderabbit", Account: "fixture-account", Channels: []string{"cli"}, Fingerprint: strings.Repeat("e", 64)}
	engine, err := reviewexec.New(store, []reviewexec.Capability{capability})
	if err != nil {
		t.Fatal(err)
	}
	engine.SetNamedCIWatchReader(capability.ID, 112, reader)
	mux := http.NewServeMux()
	engine.Register(mux)
	enroll := func(key, ttl string) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"notify_on_success":true,"ttl_seconds":` + ttl + `,"pull_number":7,"workflow_id":30,"job_name":"test [linux]","head_sha":"` + strings.Repeat("a", 40) + `","base_sha":"` + strings.Repeat("b", 40) + `"}`
		req := httptest.NewRequest("POST", "/api/v1/projects/fixture/reviews/ci/named-watch", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-FC-Worker", worker)
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	queryTTL := func(key, ttl string) core.NamedCIWatch {
		t.Helper()
		w := enroll(key, ttl)
		var watch core.NamedCIWatch
		if w.Code != 202 || json.Unmarshal(w.Body.Bytes(), &watch) != nil || watch.ID == "" || watch.ExpiresAt == "" {
			t.Fatalf("enroll returned %d: %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "reader_pin") || strings.Contains(w.Body.String(), "owner/repo") {
			t.Fatalf("leaked private identity: %s", w.Body.String())
		}
		return watch
	}
	query := func(key string) core.NamedCIWatch { t.Helper(); return queryTTL(key, "900") }
	watch := query("fixture-key")
	// A new key reuses an equivalent watch only when it covers the requested lifetime.
	if again := queryTTL("different-key", "600"); again.ID != watch.ID || again.ExpiresAt != watch.ExpiresAt {
		t.Fatal("duplicate enrollment created a second watch")
	}
	if w := enroll("longer-key", "1800"); w.Code != 409 || !strings.Contains(w.Body.String(), "requested lifetime") {
		t.Fatalf("an equivalent watch expiring too soon was reused: %d %s", w.Code, w.Body.String())
	}
	candidate, err := store.ReadNamedCIWatchCandidate(ctx, watch.ID)
	if err != nil {
		t.Fatal(err)
	}
	state(false, false)
	proof, ok, err := reader.QualifyNamedWatchSuccess(ctx, candidate.Identity, 112)
	if err != nil || !ok {
		t.Fatalf("no sealed completion: %v", err)
	}
	settled, err := store.SettleNamedCIWatchCandidate(ctx, candidate, proof)
	if err != nil || settled.SettledAt == nil {
		t.Fatalf("no settlement: %v", err)
	}
	beforeReplay := calls()
	replay := query("fixture-key")
	if replay.ID != watch.ID || replay.ExpiresAt != watch.ExpiresAt || replay.SettledAt == nil || *replay.SettledAt != *settled.SettledAt || calls() != beforeReplay {
		t.Fatal("receipt replay lost original outcome or called provider")
	}
	sub := core.ConnectorEventSubscription{CredentialID: credential, ProjectID: project, WorkerID: worker}
	activity, _, _, err := store.ConnectorWorkerAttention(ctx, sub, 8)
	if err != nil || len(activity) != 1 || activity[0].Kind != "message" {
		t.Fatalf("expected exactly one real worker notice: %+v %v", activity, err)
	}
}
