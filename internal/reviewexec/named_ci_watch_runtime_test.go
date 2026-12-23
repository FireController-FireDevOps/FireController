package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type syntheticNamedCIReader struct {
	registrations, observations int
	observationErr              error
	registrationErr             error
	onRegister                  func()
	exact                       core.NamedCIWatchIdentity
	actor                       reviewprovider.Author
	actorErr                    error
	actorReads                  int
	observed                    []core.NamedCIWatchIdentity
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
	return r.exact, reviewprovider.NamedWaitRegistration{}, r.registrationErr
}
func (r *syntheticNamedCIReader) QualifyNamedWatchSuccess(_ context.Context, identity core.NamedCIWatchIdentity, _ int64) (reviewprovider.NamedWaitSuccess, bool, error) {
	r.observations++
	r.observed = append(r.observed, identity)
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
	requestNamed := func(token string, explicit bool, jobName string) *httptest.ResponseRecorder {
		t.Helper()
		body := encoded(map[string]any{"notify_on_success": explicit, "pull_number": 42, "head_sha": head, "base_sha": base, "workflow_id": 10, "job_name": jobName, "ttl_seconds": 900})
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-FC-Worker", worker)
		req.Header.Set("Idempotency-Key", "fixture-enrollment")
		w := httptest.NewRecorder()
		f.serveReview(w, req)
		return w
	}
	request := func(token string, explicit bool) *httptest.ResponseRecorder {
		t.Helper()
		return requestNamed(token, explicit, "Lint")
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
	for _, jobName := range []string{" Lint", "Lint "} {
		before := fake.registrations
		r := requestNamed(f.writer, true, jobName)
		if r.Code != http.StatusBadRequest || !strings.Contains(r.Body.String(), "validation_failed") ||
			fake.registrations != before {
			t.Fatalf("padded name reached reader: status=%d calls=%d", r.Code, fake.registrations-before)
		}
	}
	if r := request(f.writer, true); r.Code != 409 || fake.registrations != 2 {
		t.Fatalf("unsealed fixture created a watch: %d %s", r.Code, r.Body.String())
	}

	fake.registrationErr = fmt.Errorf("qualification: %w", &reviewprovider.Error{
		Code: "provider_rate_limited", Status: http.StatusForbidden, RetryAfterSeconds: 120,
	})
	if r := request(f.writer, true); r.Code != http.StatusTooManyRequests ||
		!strings.Contains(r.Body.String(), `"code":"provider_rate_limited"`) || fake.registrations != 3 {
		t.Fatalf("provider throttle did not become typed HTTP 429: %d %s", r.Code, r.Body.String())
	}
	if r := request(f.writer, true); r.Code != http.StatusTooManyRequests || fake.registrations != 3 {
		t.Fatalf("same enrollment retried provider during cooldown: %d %s", r.Code, r.Body.String())
	}
	fake.registrationErr = nil
	f.e.namedCIWatches.cooldown = time.Time{} // end the throttle cooldown for the next cases

	observed := time.Now()
	for _, tc := range []struct {
		name   string
		timing reviewprovider.RetryTimingEvidence
		header string
	}{
		{"no delay", reviewprovider.RetryTimingEvidence{State: "unknown", ObservedAt: observed}, ""},
		{"explicit delay", reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: observed, NotBefore: observed.Add(120 * time.Second)}, "120"},
		{"fractional floor", reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: observed, NotBefore: observed.Add(119*time.Second + time.Millisecond)}, "120"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := fake.registrations
			fake.registrationErr = &reviewprovider.Error{Code: "provider_unavailable", Status: http.StatusServiceUnavailable, RetryTiming: tc.timing}
			r := request(f.writer, true)
			if r.Code != http.StatusServiceUnavailable || r.Header().Get("Retry-After") != tc.header ||
				!strings.Contains(r.Body.String(), "provider_unavailable") || fake.registrations != before+1 {
				t.Fatalf("provider unavailable: status=%d headers=%v body=%s calls=%d", r.Code, r.Header(), r.Body.String(), fake.registrations-before)
			}
			if tc.timing.State == "proven" {
				if !f.e.namedCIWatches.cooldown.Equal(tc.timing.NotBefore) {
					t.Fatal("enrollment did not retain the proven reader floor")
				}
				if next := request(f.writer, true); next.Code != 429 || fake.registrations != before+1 {
					t.Fatalf("enrollment floor allowed another read: %d calls=%d", next.Code, fake.registrations-before)
				}
				f.e.namedCIWatches.cooldown = time.Time{}
			} else if !f.e.namedCIWatches.cooldown.IsZero() {
				t.Fatal("unproven timing changed the reader floor")
			}
		})
	}
	fake.registrationErr = nil

	var revision int64
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT max(revision) FROM review_execution_config WHERE project_id=?`, attemptProject).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	pin := core.NamedCIWatchReaderPin{Capability: capability.ID, Fingerprint: capability.Fingerprint, Account: exact.AccountID}
	insert := func(instance string, expiry time.Time, pauseRevision int64, identity core.NamedCIWatchIdentity) {
		data, _ := json.Marshal(struct {
			core.NamedCIWatchIdentity
			Pin                     core.NamedCIWatchReaderPin `json:"reader_pin"`
			EnrollmentPauseRevision int64                      `json:"enrollment_pause_revision"`
		}{identity, pin, pauseRevision})
		exec(`INSERT INTO named_ci_watches VALUES(?,?,?,?,'exec-writer-cred',?,?,NULL)`, core.NewID("ci_watch"), instance, attemptProject, worker, string(data), core.ReceiptTimestamp(expiry))
	}
	now := time.Now()
	restored, expired := exact, exact
	restored.RunID, expired.RunID = exact.RunID+1, exact.RunID+2
	insert("restored-other-instance", now.Add(time.Minute), 0, restored)
	insert(f.store.InstanceID(), now.Add(-time.Second), 0, expired)
	insert(f.store.InstanceID(), now.Add(time.Hour), 0, exact)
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
	if len(fake.observed) != 1 || fake.observed[0] != exact {
		t.Fatalf("same instance restart must poll only the eligible row: %#v", fake.observed)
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

	before := fake.observations
	unavailable := &reviewprovider.Error{Code: "provider_unavailable", Status: http.StatusServiceUnavailable, Message: "fixture raw diagnostic"}
	fake.observationErr = unavailable
	failedStep := func() {
		t.Helper()
		if err := f.e.sweepNamedCIWatchOnce(t.Context()); err == nil ||
			!strings.Contains(err.Error(), "could not verify") || strings.Contains(err.Error(), "fixture raw diagnostic") {
			t.Fatalf("unexpected provider error not safely reported: %v", err)
		}
	}
	failedStep()
	clock = clock.Add(namedCIWatchInterval)
	unavailable.RetryTiming = reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: clock, NotBefore: clock.Add(2 * time.Minute)}
	failedStep()
	if fake.observations != before+2 {
		t.Fatal("503 without proven timing delayed the next provider read")
	}
	clock = clock.Add(namedCIWatchInterval)
	step()
	if fake.observations != before+2 {
		t.Fatal("scheduled read ignored the proven provider retry floor")
	}
	clock = unavailable.RetryTiming.NotBefore
	fake.observationErr = nil
	step()
	if fake.observations != before+3 {
		t.Fatal("provider did not resume at the proven retry floor")
	}
	fake.observations = before // Preserve the remaining fixture's consent counter expectations.

	exec(`INSERT INTO worker_pause_state VALUES(?,?,1,1,'bounded fixture pause')`, attemptProject, worker)
	exec(`UPDATE worker_pause_state SET revision=2,paused=0,reason='' WHERE project_id=? AND worker_id=?`, attemptProject, worker)
	restart(reader)
	step()
	if fake.observations != 3 {
		t.Fatal("a completed pause/resume revived old consent before startup scan")
	}
	insert(f.store.InstanceID(), now.Add(2*time.Hour), 2, exact)
	step()
	if fake.observations != 4 {
		t.Fatal("freshly opted-in current pause revision was not discovered")
	}

	// A queue edit is a new configuration revision with the same reader.
	// A sweep looks at one watch, soonest expiry first: the refused old one, then
	// the current one.
	f.configure(t, attemptProject, capability.ID, revision, false)
	restart(reader)
	step()
	step()
	if fake.observations != 5 {
		t.Fatal("an ordinary configuration revision ended the retained watch")
	}
	f.configure(t, attemptProject, capability.ID, revision+1, true)
	restart(reader)
	step()
	step()
	if fake.observations != 5 {
		t.Fatal("project configuration changed; retained watch must not poll")
	}
}

func TestNamedCIWatchProviderObservationDiagnostics(t *testing.T) {
	now := time.Now()
	watch := &namedCIWatchRuntime{now: func() time.Time { return now }}
	err := watch.namedCIWatchObservationError(t.Context(), fmt.Errorf("read: %w", &reviewprovider.Error{
		Code: "provider_not_found", Status: http.StatusNotFound,
	}))
	if err != nil {
		t.Fatalf("stale or removed provider object is not a terminal result: %v", err)
	}
	err = watch.namedCIWatchObservationError(t.Context(), fmt.Errorf("read: %w", &reviewprovider.Error{
		Code: "provider_rate_limited", Status: http.StatusForbidden, RetryAfterSeconds: 120,
	}))
	if err != nil || !watch.cooldown.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("rate limit should retain provider cooldown, err=%v cooldown=%v", err, watch.cooldown)
	}
	const private = "fixture private backend detail"
	err = watch.namedCIWatchObservationError(t.Context(), errors.New(private))
	var diagnostic *core.Error
	if !errors.As(err, &diagnostic) || diagnostic.Code != "named_ci_watch_observation_failed" ||
		strings.Contains(diagnostic.Message, private) {
		t.Fatalf("unexpected observation did not become a safe diagnostic: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = watch.namedCIWatchObservationError(ctx, context.Canceled); err != nil {
		t.Fatalf("normal sweep cancellation should not emit diagnostics: %v", err)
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

type namedWatchWaitContext struct {
	context.Context
	waiting chan struct{}
}

func (c namedWatchWaitContext) Done() <-chan struct{} {
	close(c.waiting)
	return c.Context.Done()
}

func TestNamedCIWatchSweepReservesNextPermit(t *testing.T) {
	for _, cancelSweep := range []bool{false, true} {
		name := "reserve"
		if cancelSweep {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			n := &namedCIWatchRuntime{flight: make(chan struct{}, 1)}
			requirePermit := func(stage string) {
				t.Helper()
				select {
				case <-n.flight:
				default:
					t.Fatalf("%s: expected a held permit", stage)
				}
			}
			if !n.acquire() {
				t.Fatal("initial enrollment could not acquire permit")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			waiting := make(chan struct{})
			acquired := make(chan bool, 1)
			go func() { acquired <- n.acquireSweep(namedWatchWaitContext{ctx, waiting}) }()
			select {
			case <-waiting:
			case <-ctx.Done():
				t.Fatal("sweep did not reserve")
			}
			if n.acquireSweep(ctx) {
				t.Fatal("concurrent sweep replaced existing reservation")
			}
			if cancelSweep {
				cancel()
			} else {
				requirePermit("initial enrollment before handoff")
				if n.acquire() {
					t.Fatal("new enrollment overtook due sweep")
				}
			}
			select {
			case got := <-acquired:
				if got == cancelSweep {
					t.Fatalf("sweep acquired = %t, cancellation = %t", got, cancelSweep)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("reserved sweep did not resolve")
			}
			requirePermit("initial enrollment or acquired sweep")
			if !n.acquire() {
				t.Fatal("reservation or permit leaked")
			}
			requirePermit("final enrollment")
		})
	}
}

func TestNamedCIWatchSweepKeepsRunningAndStopsWhileDiagnosticSinkBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		const interval = time.Second
		diagnostic := errors.New("sanitized fixture diagnostic")
		sweepCount := 0
		reportStarted := make(chan error, 4)
		releaseReport := make(chan struct{})
		defer close(releaseReport)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runNamedCIWatchSweep(ctx, interval, func(context.Context) error {
				sweepCount++
				return diagnostic
			}, func(err error) {
				reportStarted <- err
				<-releaseReport
			})
		}()

		time.Sleep(interval)
		synctest.Wait()
		select {
		case got := <-reportStarted:
			if got != diagnostic {
				t.Fatalf("diagnostic changed: %v", got)
			}
		default:
			t.Fatal("healthy handoff never started the first diagnostic")
		}
		time.Sleep(2 * interval)
		synctest.Wait()
		if sweepCount != 3 {
			t.Fatalf("blocked diagnostic stopped subsequent sweeps: got %d, want 3", sweepCount)
		}
		if len(reportStarted) != 0 {
			t.Fatalf("blocked diagnostic allowed %d additional reports", len(reportStarted))
		}

		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("sweep did not join while its diagnostic reporter was still blocked")
		}
	})
}
