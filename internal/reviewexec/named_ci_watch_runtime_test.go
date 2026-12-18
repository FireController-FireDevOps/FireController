package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type syntheticNamedCIReader struct {
	registrations, observations int
	observationErr              error
	onRegister                  func()
	exact                       core.NamedCIWatchIdentity
	actor                       reviewprovider.Author
	actorErr                    error
	actorReads                  int
}

func (r *syntheticNamedCIReader) CurrentActor(context.Context) (reviewprovider.Author, error) {
	r.actorReads++
	return r.actor, r.actorErr
}

func (r *syntheticNamedCIReader) QualifyNamedWatchRegistration(context.Context, reviewprovider.CITarget, reviewprovider.CIMainJobSelector, int64) (core.NamedCIWatchIdentity, reviewprovider.NamedWaitRegistration, error) {
	r.registrations++
	if r.onRegister != nil {
		r.onRegister()
	}
	return r.exact, reviewprovider.NamedWaitRegistration{}, nil
}
func (r *syntheticNamedCIReader) QualifyNamedWatchSuccess(context.Context, core.NamedCIWatchIdentity, int64) (reviewprovider.NamedWaitSuccess, bool, error) {
	r.observations++
	return reviewprovider.NamedWaitSuccess{}, false, r.observationErr
}

func TestNamedCIWatchRuntimeStaticOptInAndRestartFences(t *testing.T) {
	f := attemptProjectionFixture(t, false)
	const worker = "named-fixture-worker"
	exec := func(q string, args ...any) {
		t.Helper()
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, q, args...)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO workers(project_id,id,name) VALUES(?,?,'Fixture Worker')`, attemptProject, worker)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	capability := f.e.capabilities["test-capability"]
	capability.Fingerprint = strings.Repeat("c", 64)
	f.e.capabilities[capability.ID] = capability
	exact := core.NamedCIWatchIdentity{Repository: "owner/repo", RepositoryID: 801, HeadSHA: head, BaseSHA: base, MergeSHA: strings.Repeat("d", 40),
		BaseRef: "develop", GateRef: "main", PullNumber: 42, WorkflowID: 10, RunID: 11, Attempt: 1, JobID: 12, JobName: "Lint", CheckName: "lint", CheckRunID: 13,
		CheckSuiteID: 14, CheckAppID: 15, AccountID: 16}
	fake := &syntheticNamedCIReader{exact: exact}
	path := "/api/v1/projects/" + attemptProject + "/reviews/ci/named-watch"
	request := func(token string, explicit bool) *httptest.ResponseRecorder {
		t.Helper()
		body := encoded(map[string]any{"notify_on_success": explicit, "pull_number": 42, "head_sha": head, "base_sha": base, "workflow_id": 10, "job_name": "Lint", "ttl_seconds": 900})
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-FC-Worker", worker)
		req.Header.Set("Idempotency-Key", "fixture-enrollment")
		w := httptest.NewRecorder()
		f.serveReview(w, req)
		return w
	}
	if r := request(f.writer, true); r.Code != 404 {
		t.Fatalf("default-off route exists: %d %s", r.Code, r.Body.String())
	}
	<-f.e.StartNamedCIWatchSweep(t.Context(), nil)
	restart := func(reader namedCIWatchReader) {
		f.e.namedCIWatches = &namedCIWatchRuntime{readers: map[string]namedCIWatchReader{capability.ID: reader}, flight: make(chan struct{}, 1)}
	}
	reader := namedCIWatchReader{fake, capability.Fingerprint, exact.AccountID}
	restart(reader)
	for _, tc := range []struct {
		token    string
		explicit bool
	}{
		{f.writer, false}, {f.writer, true}, {f.reader, true}, {f.admin, true}, {f.other, true},
	} {
		if r := request(tc.token, tc.explicit); r.Code < 400 {
			t.Fatalf("unqualified enrollment accepted: %d", r.Code)
		}
	}
	if fake.registrations != 0 {
		t.Fatal("provider observed before authorized static opt-in")
	}
	exec(`INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES('exec-writer-cred',?,?)`, attemptProject, worker)
	fake.onRegister = func() { exec(`UPDATE grants SET can_write=0 WHERE credential_id='exec-writer-cred'`) }
	if r := request(f.writer, true); r.Code != 403 {
		t.Fatalf("write changed while provider ran: %d %s", r.Code, r.Body.String())
	}
	if fake.registrations != 1 {
		t.Fatalf("static reader should be called once; calls=%d", fake.registrations)
	}
	exec(`UPDATE grants SET can_write=1 WHERE credential_id='exec-writer-cred'`)
	fake.onRegister = nil
	exec(`INSERT INTO oauth_clients VALUES('fake-client','','none','Fake','[]','')`)
	exec(`INSERT INTO oauth_grants VALUES('fake-grant','fake-client','exec-writer-cred','inert-refresh','','','','','',1)`)
	if r := request(f.writer, true); r.Code < 400 || fake.registrations != 1 {
		t.Fatalf("revoked OAuth granted static enrollment: %d %d", r.Code, fake.registrations)
	}
	exec(`DELETE FROM oauth_grants WHERE id='fake-grant'`) // Restore the independent synthetic static fixture.
	if r := request(f.writer, true); r.Code != 409 || fake.registrations != 2 {
		t.Fatalf("unsealed fixture created a watch: %d %s", r.Code, r.Body.String())
	}

	var revision int64
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT max(revision) FROM review_execution_config WHERE project_id=?`, attemptProject).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	pin := core.NamedCIWatchReaderPin{Capability: capability.ID, Fingerprint: capability.Fingerprint, Revision: revision, Account: exact.AccountID}
	insert := func(instance string, expiry time.Time, pauseRevision int64) {
		data, _ := json.Marshal(struct {
			core.NamedCIWatchIdentity
			Pin                     core.NamedCIWatchReaderPin `json:"reader_pin"`
			EnrollmentPauseRevision int64                      `json:"enrollment_pause_revision"`
		}{exact, pin, pauseRevision})
		exec(`INSERT INTO named_ci_watches VALUES(?,?,?,?,'exec-writer-cred',?,?,NULL)`, core.NewID("ci_watch"), instance, attemptProject, worker, string(data), core.ReceiptTimestamp(expiry))
	}
	now := time.Now()
	insert("restored-other-instance", now.Add(time.Minute), 0)
	insert(f.store.InstanceID(), now.Add(-time.Second), 0)
	insert(f.store.InstanceID(), now.Add(time.Hour), 0)
	step := func() {
		t.Helper()
		if err := f.e.sweepNamedCIWatchOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	wrong := reader
	wrong.fingerprint = strings.Repeat("e", 64)
	restart(wrong)
	step()
	if fake.observations != 0 {
		t.Fatal("changed reader binding polled")
	}
	restart(reader)
	f.e.deploymentDrain("begin")
	step()
	if fake.observations != 0 {
		t.Fatal("draining runtime polled")
	}
	f.e.deploymentDrain("cancel")
	step()
	if fake.observations != 1 {
		t.Fatal("same instance restart must discover only its eligible row")
	}
	clock := time.Now()
	f.e.namedCIWatches.now = func() time.Time { return clock }
	fake.observationErr = &reviewprovider.Error{Code: "provider_rate_limited", RetryAfterSeconds: 120}
	step()
	if fake.observations != 2 {
		t.Fatal("expected one backoff-producing observation")
	}
	step()
	if fake.observations != 2 {
		t.Fatal("provider cooldown ignored")
	}
	clock = clock.Add(2 * time.Minute)
	fake.observationErr = nil
	step()
	if fake.observations != 3 {
		t.Fatal("provider did not resume after fake clock elapsed")
	}

	exec(`INSERT INTO worker_pause_state VALUES(?,?,1,1,'bounded fixture pause')`, attemptProject, worker)
	exec(`UPDATE worker_pause_state SET revision=2,paused=0,reason='' WHERE project_id=? AND worker_id=?`, attemptProject, worker)
	restart(reader)
	step()
	if fake.observations != 3 {
		t.Fatal("a completed pause/resume revived old consent before startup scan")
	}
	insert(f.store.InstanceID(), now.Add(2*time.Hour), 2)
	step()
	if fake.observations != 4 {
		t.Fatal("freshly opted-in current pause revision was not discovered")
	}

	f.configure(t, attemptProject, capability.ID, revision, true)
	restart(reader)
	step()
	if fake.observations != 4 {
		t.Fatal("project configuration changed; retained watch must not poll")
	}
}

func TestNamedCIWatchUnpinnedReaderAdoptsCredentialUserOnce(t *testing.T) {
	fake := &syntheticNamedCIReader{actorErr: context.DeadlineExceeded}
	n := &namedCIWatchRuntime{readers: map[string]namedCIWatchReader{"cap": {fake, "fp", 0}}, flight: make(chan struct{}, 1)}
	if _, ok := n.reader(t.Context(), "cap"); ok {
		t.Fatal("failed actor read enabled the reader")
	}
	fake.actorErr, fake.actor = nil, reviewprovider.Author{ID: 77, Login: "bot", Kind: "Bot"}
	if _, ok := n.reader(t.Context(), "cap"); ok {
		t.Fatal("a non-user credential became a reader")
	}
	fake.actor = reviewprovider.Author{ID: 88, Login: "person", Kind: "User"}
	for range 2 {
		if r, ok := n.reader(t.Context(), "cap"); !ok || r.account != 88 {
			t.Fatalf("user credential not adopted: %+v %v", r, ok)
		}
	}
	if fake.actorReads != 3 {
		t.Fatalf("adopted account should be read once after success; reads=%d", fake.actorReads)
	}
	pinned := &syntheticNamedCIReader{}
	n.readers["pinned"] = namedCIWatchReader{pinned, "fp", 5}
	if r, ok := n.reader(t.Context(), "pinned"); !ok || r.account != 5 || pinned.actorReads != 0 {
		t.Fatal("an operator pin must not be replaced or reread")
	}
	if _, ok := n.reader(t.Context(), "missing"); ok {
		t.Fatal("unknown capability became a reader")
	}
}
