package reviewprovider_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestNamedCIWatchHTTPEnrollsAndSchedulerPublishesExactlyOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the real scheduler interval")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	s := fixturestore.Open(t, filepath.Join(t.TempDir(), "private"), "named-ci-integrated", inbox.EnsureSchema, jobs.EnsureSchema, reviews.EnsureSchema, reviewexec.EnsureSchema, core.EnsureNamedCIWatchSchema)
	if err := s.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	const project, worker, other = "fixture-project", "named-worker", "other-worker"
	const token = "synthetic-named-ci-watch-token"
	mutate := func(fn func(context.Context, *sql.Tx) error) {
		t.Helper()
		if err := s.BackgroundWrite(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	mutate(func(ctx context.Context, tx *sql.Tx) error {
		for _, row := range []struct {
			q string
			a []any
		}{
			{`INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,?,20,'owner/repo')`, []any{project, project}},
			{`INSERT INTO workers(project_id,id,name) VALUES(?,?,?),(?,?,?)`, []any{project, worker, worker, project, other, other}},
			{`INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES('fixture-credential','fixture-principal',?,0,0)`, []any{fmt.Sprintf("%x", sha256.Sum256([]byte(token)))}},
			{`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('fixture-credential',?,1,1)`, []any{project}},
			{`INSERT INTO review_execution_config(project_id,revision,body_json) VALUES(?,1,?)`, []any{project, `{"expected_revision":0,"capability_id":"reader","mode":"independent","queue":[7],"channels":["cli"]}`}},
		} {
			if _, err := tx.ExecContext(ctx, row.q, row.a...); err != nil {
				return fmt.Errorf("seed %s: %w", row.q, err)
			}
		}
		return core.BindConnectorCredential(ctx, tx, "fixture-credential", project, worker)
	})
	e, err := reviewexec.New(s, []reviewexec.Capability{{ID: "reader", Provider: "coderabbit", Account: "fixture-account", Channels: []string{"cli"}, Fingerprint: strings.Repeat("f", 64)}})
	if err != nil {
		t.Fatal(err)
	}
	g, state, reads := reviewprovider.NamedRuntimeFixture(t)
	e.SetNamedCIWatchReader("reader", 112, g)
	mux := http.NewServeMux()
	e.Register(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	client := server.Client()
	client.Timeout = 8 * time.Second
	path := server.URL + "/api/v1/projects/" + project + "/reviews/ci/named-watch"
	enroll := func(w string) (int, core.NamedCIWatchStatus) {
		t.Helper()
		body := fmt.Sprintf(`{"notify_on_success":true,"pull_number":7,"head_sha":%q,"base_sha":%q,"workflow_id":30,"job_name":"test [linux]","ttl_seconds":600}`, strings.Repeat("a", 40), strings.Repeat("b", 40))
		req, err := http.NewRequestWithContext(ctx, "POST", path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-FC-Worker", w)
		req.Header.Set("Idempotency-Key", "integration-enroll")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var result core.NamedCIWatchStatus
		if resp.StatusCode == http.StatusAccepted {
			if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, result
	}
	if code, _ := enroll(other); code < 400 || reads() != 0 {
		t.Fatal("wrong worker received provider access", code, reads())
	}
	code, enrolled := enroll(worker)
	if code != http.StatusAccepted || enrolled.ID == "" || enrolled.SettledAt != nil {
		t.Fatalf("enroll: %d %+v", code, enrolled)
	}
	readCount := reads()
	if code, replay := enroll(worker); code != http.StatusAccepted || replay.ID != enrolled.ID || reads() != readCount {
		t.Fatal("replay reprobed or changed receipt", code, replay, reads())
	}
	candidate, _, err := s.NextNamedCIWatch(ctx, core.NamedCIWatchCursor{})
	if err != nil || !candidate.Present() {
		t.Fatal("no eligible candidate", err)
	}
	state(false, false)
	proof, ok, err := g.QualifyNamedWatchSuccess(ctx, candidate.Identity, 112)
	if err != nil || !ok {
		t.Fatal("fixture could not prove exact success", err)
	}
	refuse := errors.New("fixture rolls back publication after insertion")
	_, err = s.SettleNamedCIWatchCandidate(ctx, candidate, proof, func(ctx context.Context, tx *sql.Tx, notice core.NamedCIWatchCompletion) error {
		_, err := inbox.PublishNewControllerMessageAt(ctx, tx, core.Scope{ProjectID: notice.ProjectID, PrincipalID: "service-named-ci-watch"}, "named-ci-watch:settled:"+notice.WatchID, notice.WorkerID, "fixture rollback", notice.SettledAt)
		if err != nil {
			return err
		}
		return refuse
	})
	if !errors.Is(err, refuse) {
		t.Fatalf("publication did not reach the rollback sentinel: %v", err)
	}
	var count int
	var settled sql.NullString
	readSettlement := func() {
		t.Helper()
		if err := s.DB().QueryRowContext(ctx, `SELECT settled_at FROM named_ci_watches WHERE id=?`, enrolled.ID).Scan(&settled); err != nil {
			t.Fatal(err)
		}
	}
	readSettlement()
	if err = s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM inbox_messages`).Scan(&count); err != nil || count != 0 || settled.Valid {
		t.Fatal("failed notice leaked or settled", count, settled, err)
	}
	drained := e.StartNamedCIWatchSweep(ctx, func(err error) { t.Error("sweep failed", err) })
	if drained == nil {
		t.Fatal("opted-in scheduler did not start")
	}
	defer func() {
		cancel()
		<-drained
	}()
	for !settled.Valid && ctx.Err() == nil {
		time.Sleep(40 * time.Millisecond)
		readSettlement()
	}
	if !settled.Valid {
		t.Fatal("scheduled settlement never committed")
	}
	var recipient, body, stamp string
	err = s.DB().QueryRowContext(ctx, `SELECT recipient_worker_id,body,created_at FROM inbox_messages WHERE project_id=?`, project).Scan(&recipient, &body, &stamp)
	if err != nil || recipient != worker || settled.String != stamp || !strings.Contains(body, "run 50, attempt 2, job 70") {
		t.Fatalf("wrong durable notice: %q %q %q %v", recipient, body, stamp, err)
	}
	var eventCount int
	err = s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM events WHERE project_id=? AND event_type='message.sent'`, project).Scan(&eventCount)
	if err != nil || eventCount != 1 {
		t.Fatal("expected one transactional wake event", eventCount, err)
	}
	code, later := enroll(worker)
	if code != http.StatusAccepted || later.SettledAt == nil || *later.SettledAt != settled.String {
		t.Fatal("receipt did not replay original settlement", code, later)
	}
}
