package reviewexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type actionsDiagnosticTestReader struct {
	refreshTestReader
	observe func(context.Context, string, int64, time.Duration) (reviewprovider.ActionsLiveness, error)
	scans   atomic.Int64
}

func (r *actionsDiagnosticTestReader) ObserveActionsLiveness(ctx context.Context, repo string, id int64, age time.Duration) (reviewprovider.ActionsLiveness, error) {
	r.scans.Add(1)
	return r.observe(ctx, repo, id, age)
}
func diagnosticFacts(repo string, id int64, count int) reviewprovider.ActionsLiveness {
	now := time.Now().UTC()
	out := reviewprovider.ActionsLiveness{Repository: repo, RepositoryID: id, ObservedAt: now, Runs: []reviewprovider.ActionsLivenessRun{}}
	for i := 0; i < count; i++ {
		row := reviewprovider.ActionsHeadRun{ID: int64(i + 1), CheckSuiteID: int64(i + 1001), WorkflowID: 30, RunNumber: int64(i + 1), RunAttempt: 2, RepositoryID: id, Repository: repo, HeadSHA: strings.Repeat("c", 40), Event: "pull_request", Status: "queued", CreatedAt: now.Add(-72 * time.Hour), UpdatedAt: now.Add(-48*time.Hour + time.Duration(i)*time.Second)}
		out.Runs = append(out.Runs, reviewprovider.ActionsLivenessRun{ActionsHeadRun: row, Aged: true, Capacity: "unknown"})
	}
	return out
}
func diagnosticSetup(t *testing.T) (*attemptFixture, core.Scope, *actionsDiagnosticTestReader) {
	t.Helper()
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, true)
	reader := &actionsDiagnosticTestReader{observe: func(_ context.Context, repo string, id int64, age time.Duration) (reviewprovider.ActionsLiveness, error) {
		if repo != "owner/repo" || id != 801 || age != 24*time.Hour {
			t.Error("caller selected provider scope", repo, id, age)
		}
		return diagnosticFacts(repo, id, 2), nil
	}}
	return f, evidenceReadScope(t, f, attemptProject, f.reader), reader
}
func TestActionsDiagnosticWorkerIsExplicitReadOnlyAndBounded(t *testing.T) {
	f, scope, reader := diagnosticSetup(t)
	beforeEvents := attemptCount(t, f.store, `SELECT count(*) FROM events`)
	beforeReceipts := attemptCount(t, f.store, `SELECT count(*) FROM receipts`)
	if _, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10); err == nil {
		t.Fatal("absent workers accepted")
	}
	cancel, done := refreshStart(t, f, reader)
	got, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 1)
	if err != nil || got.ProjectID != attemptProject || got.RepositoryID != 801 || got.Scanned != 2 || got.Aged != 2 || got.Omitted != 1 || len(got.Runs) != 1 || got.Runs[0].ID != 1 || got.Capacity != "unknown" || got.Completeness != "non_atomic_status_buckets" || reader.scans.Load() != 1 || reader.calls.Load() != 0 {
		t.Fatal(got, err, reader.scans.Load(), reader.calls.Load())
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM events`) != beforeEvents || attemptCount(t, f.store, `SELECT count(*) FROM receipts`) != beforeReceipts || attemptCount(t, f.store, `SELECT count(*) FROM review_source_refreshes`) != 0 || attemptCount(t, f.store, `SELECT count(*) FROM review_operations`) != 0 {
		t.Fatal("read created native action, event or source refresh")
	}
	refreshStop(t, cancel, done)
}
func TestActionsDiagnosticOneSlotCancellationAndSourceProjectExclusion(t *testing.T) {
	f, scope, reader := diagnosticSetup(t)
	entered, exited := make(chan struct{}), make(chan struct{})
	reader.observe = func(ctx context.Context, _ string, _ int64, _ time.Duration) (reviewprovider.ActionsLiveness, error) {
		close(entered)
		<-ctx.Done()
		close(exited)
		return reviewprovider.ActionsLiveness{}, ctx.Err()
	}
	stop, done := refreshStart(t, f, reader)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type result struct {
		facts ActionsDiagnostic
		err   error
	}
	answer := make(chan result, 1)
	go func() { facts, err := f.e.ObserveActionsDiagnostic(ctx, scope, 24, 10); answer <- result{facts, err} }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("explicit worker not entered")
	}
	if _, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10); err == nil {
		t.Fatal("second diagnostic escaped shared admission")
	}
	receipt := refreshEnqueue(t, f, "diagnostic-project-exclusion", refreshRequest())
	worked, err := f.e.refreshNextScheduled(t.Context(), map[string]TargetReader{"test-capability": reader}, newSourceRefreshSchedule())
	if err != nil || worked || reader.calls.Load() != 0 || refreshRead(t, f, receipt.ID).State != "queued" {
		t.Fatal("diagnostic bypassed project source serialization", worked, err)
	}
	cancel()
	select {
	case a := <-answer:
		if a.err == nil || !reflect.DeepEqual(a.facts, ActionsDiagnostic{}) {
			t.Fatal("cancellation credited facts", a)
		}
	case <-time.After(time.Second):
		t.Fatal("caller cancellation unbounded")
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("provider read not cancelled")
	}
	refreshWait(t, f, receipt.ID, "completed")
	refreshStop(t, stop, done)
	if reader.scans.Load() != 1 {
		t.Fatal("cancellation retried", reader.scans.Load())
	}
	// No interrupted diagnostic is replayed on restart. Pending ordinary source
	// work keeps its existing, separate restart semantics.
	reader.observe = func(_ context.Context, repo string, id int64, _ time.Duration) (reviewprovider.ActionsLiveness, error) {
		return diagnosticFacts(repo, id, 0), nil
	}
	restart, restarted := refreshStart(t, f, reader)
	if reader.scans.Load() != 1 {
		t.Fatal("restart automatically replayed a diagnostic", reader.scans.Load())
	}
	got, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10)
	if err != nil || got.Scanned != 0 || reader.scans.Load() != 2 {
		t.Fatal("restart replayed diagnostic", got, err, reader.scans.Load())
	}
	refreshStop(t, restart, restarted)
	if got := reader.scans.Load(); got != 2 {
		t.Fatalf("worker replayed a diagnostic before stopping: scans=%d, want 2", got)
	}
}

func TestFinishActionsDiagnosticWakesSourceAfterReleasingProject(t *testing.T) {
	f, _, _ := diagnosticSetup(t)
	active := &actionsDiagnosticRequest{result: make(chan actionsDiagnosticAnswer, 1)}
	stale := &actionsDiagnosticRequest{result: make(chan actionsDiagnosticAnswer, 1)}
	f.e.actionsDiagnosticCurrent = active
	f.e.actionsDiagnosticProject = attemptProject
	f.e.finishActionsDiagnosticWithWake(stale, actionsDiagnosticAnswer{}, func() {
		t.Fatal("stale diagnostic signaled source scheduler")
	})
	woken := false
	f.e.finishActionsDiagnosticWithWake(active, actionsDiagnosticAnswer{}, func() {
		if !f.e.actionsDiagnosticMu.TryLock() {
			t.Fatal("scheduler was signaled with the reservation lock still held")
		}
		defer f.e.actionsDiagnosticMu.Unlock()
		if f.e.actionsDiagnosticCurrent != nil || f.e.actionsDiagnosticProject != "" {
			t.Fatal("scheduler was signaled before the project was released")
		}
		woken = true
	})
	if !woken {
		t.Fatal("scheduler was not signaled when the project was released")
	}
}

// Resolve fixture identity on the test goroutine. The source callback
// reports an ordinary error and can always return to its supervisor.
func diagnosticBindingMutation(t *testing.T, f *attemptFixture, change, capability string) (func() error, <-chan error) {
	t.Helper()
	admin := f.scope(t, attemptProject, f.admin, true)
	result := make(chan error, 1)
	return func() (err error) {
		defer func() {
			select {
			case result <- err:
			default:
			}
		}()
		var sql string
		var args []any
		switch change {
		case "configuration":
			previous := int64(1)
			_, err = f.e.Configure(context.Background(), admin, "config-"+attemptProject+"-1", Configuration{
				ExpectedRevision: &previous, CapabilityID: capability, Mode: "independent", Queue: []int64{2, 4}, Channels: []string{"cli", "hosted"}, Paused: true,
			})
			return err
		case "repository":
			sql, args = `UPDATE projects SET github_repository_id=999 WHERE id=?`, []any{attemptProject}
		case "revoked":
			sql = `UPDATE credentials SET revoked=1 WHERE id='exec-reader-cred'`
		case "read_grant", "read_removed":
			sql = `UPDATE grants SET can_read=0 WHERE credential_id='exec-reader-cred'`
		case "restore_hold":
			sql = `INSERT INTO metadata(key,value) VALUES('restore:provider_state','held')`
		default:
			return errors.New("unrecognized diagnostic fixture mutation")
		}
		_, err = f.store.DB().Exec(sql, args...)
		return err
	}, result
}

func requireDiagnosticMutation(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("diagnostic fixture mutation: %v", err)
		}
	default:
		t.Fatal("diagnostic fixture mutation was not attempted")
	}
}

func TestActionsDiagnosticFreshBindingAndAuthorityRechecked(t *testing.T) {
	for _, change := range []string{"configuration", "repository", "revoked", "read_grant", "restore_hold"} {
		t.Run(change, func(t *testing.T) {
			f, scope, reader := diagnosticSetup(t)
			mutate, mutationResult := diagnosticBindingMutation(t, f, change, "other-account")
			reader.observe = func(_ context.Context, repo string, id int64, _ time.Duration) (reviewprovider.ActionsLiveness, error) {
				if err := mutate(); err != nil {
					return reviewprovider.ActionsLiveness{}, err
				}
				return diagnosticFacts(repo, id, 1), nil
			}
			cancel, done := refreshStart(t, f, reader)
			got, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10)
			refreshStop(t, cancel, done)
			requireDiagnosticMutation(t, mutationResult)
			if err == nil || !reflect.DeepEqual(got, ActionsDiagnostic{}) || reader.scans.Load() != 1 {
				t.Fatal("stale scoped facts returned", got, err)
			}
		})
	}
}
func TestActionsDiagnosticProviderErrorRequiresCurrentBinding(t *testing.T) {
	f, scope, reader := diagnosticSetup(t)
	mutate, mutationResult := diagnosticBindingMutation(t, f, "configuration", "other-account")
	reader.observe = func(context.Context, string, int64, time.Duration) (reviewprovider.ActionsLiveness, error) {
		if err := mutate(); err != nil {
			return reviewprovider.ActionsLiveness{}, err
		}
		return reviewprovider.ActionsLiveness{}, &reviewprovider.Error{Code: "provider_rate_limited"}
	}
	cancel, done := refreshStart(t, f, reader)
	got, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10)
	refreshStop(t, cancel, done)
	requireDiagnosticMutation(t, mutationResult)
	var stale, want *core.Error
	if !errors.As(err, &stale) || !errors.As(actionsDiagnosticUnavailable(), &want) ||
		stale.Code != want.Code || !reflect.DeepEqual(stale.Details, want.Details) || !reflect.DeepEqual(got, ActionsDiagnostic{}) {
		t.Fatalf("stale diagnostic result: %+v, %v", got, err)
	}
}

func TestActionsDiagnosticPreservesOnlySafeProviderLimitReasons(t *testing.T) {
	for _, tc := range []struct{ code, want string }{
		{"provider_response_too_large", "provider_response_too_large"},
		{"provider_inventory_incomplete", "provider_inventory_incomplete"},
		{"provider_observation_changed", "provider_observation_changed"},
		{"provider_unauthorized", "provider_unauthorized"},
		{"provider_internal_detail", "provider_unavailable"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			err := actionsDiagnosticProviderFailure(&reviewprovider.Error{Code: tc.code, Status: 429, Message: "PRIVATE_PROVIDER_MESSAGE", RetryAfterSeconds: 3600})
			var failure *core.Error
			if !errors.As(err, &failure) || failure.Code != "actions_diagnostic_unavailable" || failure.Status != 503 ||
				!reflect.DeepEqual(failure.Details, map[string]string{"reason": tc.want}) ||
				strings.Contains(failure.Message, "PRIVATE_PROVIDER_MESSAGE") {
				t.Fatalf("unexpected provider diagnostic mapping: %#v", failure)
			}
		})
	}
}

func TestActionsDiagnosticProviderFailureAndForgedFactsRetainNoPartialResult(t *testing.T) {
	for _, kind := range []string{"failure", "repository", "nil_rows", "future", "identity", "number", "state", "head", "capacity", "stale_result", "event", "forged_age"} {
		t.Run(kind, func(t *testing.T) {
			f, scope, reader := diagnosticSetup(t)
			reader.observe = func(_ context.Context, repo string, id int64, _ time.Duration) (reviewprovider.ActionsLiveness, error) {
				facts := diagnosticFacts(repo, id, 2)
				switch kind {
				case "failure":
					return facts, errors.New("PRIVATE_PROVIDER_FAILURE")
				case "repository":
					facts.RepositoryID++
				case "nil_rows":
					facts.Runs = nil
				case "future":
					facts.ObservedAt = time.Now().Add(time.Hour)
				case "identity":
					facts.Runs[1].ID = facts.Runs[0].ID
				case "number":
					facts.Runs[1].RunNumber = facts.Runs[0].RunNumber
				case "state":
					facts.Runs[0].Status = "completed"
				case "head":
					facts.Runs[0].HeadSHA = strings.Repeat("C", 40)
				case "capacity":
					facts.Runs[0].Capacity = "free"
				case "event":
					facts.Runs[0].Event = "private\ntext"
				case "forged_age":
					facts.Runs[0].UpdatedAt = facts.ObservedAt
				case "stale_result":
					facts.ObservedAt = time.Now().Add(-time.Hour)
				}
				return facts, nil
			}
			cancel, done := refreshStart(t, f, reader)
			got, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10)
			if err == nil || !reflect.DeepEqual(got, ActionsDiagnostic{}) || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("failed/forged facts survived", got, err)
			}
			refreshStop(t, cancel, done)
		})
	}
}
func TestActionsDiagnosticHTTPUsesReadGrantRejectsForeignScopeAndStrictInputs(t *testing.T) {
	f, _, reader := diagnosticSetup(t)
	cancel, done := refreshStart(t, f, reader)
	defer refreshStop(t, cancel, done)
	mux := http.NewServeMux()
	f.e.Register(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	for _, body := range []string{`{}`, `null`, `{"age_hours":0,"limit":10}`, `{"age_hours":24,"limit":21}`, `{"age_hours":24,"limit":10,"repository":"foreign/repo"}`, `{"age_hours":24,"age_hours":25,"limit":10}`, `{"age_hours":null,"limit":10}`} {
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/v1/projects/"+attemptProject+"/reviews/actions-liveness/observe", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+f.reader)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 400 {
			t.Fatal("invalid input accepted", body, response.StatusCode)
		}
	}
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/v1/projects/"+otherAttemptProject+"/reviews/actions-liveness/observe", strings.NewReader(`{"age_hours":24,"limit":10}`))
	request.Header.Set("Authorization", "Bearer "+f.reader)
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 403 || reader.scans.Load() != 0 {
		t.Fatal("foreign project reached provider", response.StatusCode, reader.scans.Load())
	}
	request, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/api/v1/projects/"+attemptProject+"/reviews/actions-liveness/observe", strings.NewReader(`{"age_hours":24,"limit":10}`))
	request.Header.Set("Authorization", "Bearer "+f.reader)
	response, err = server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var got ActionsDiagnostic
	if response.StatusCode != 200 || json.NewDecoder(response.Body).Decode(&got) != nil || got.ProjectID != attemptProject || reader.scans.Load() != 1 {
		t.Fatal("bound read grant failed", response.StatusCode, got, reader.scans.Load())
	}
}

func TestActionsDiagnosticProjectionByteBoundAndStableOrdering(t *testing.T) {
	now := time.Now().UTC()
	request := &actionsDiagnosticRequest{started: now.Add(-time.Second), binding: actionsDiagnosticBinding{project: strings.Repeat("p", 128), repository: strings.Repeat("r", 100) + "/" + strings.Repeat("n", 100), repositoryID: 801}, age: 24, limit: 20}
	facts := diagnosticFacts(request.binding.repository, 801, 20)
	for i := range facts.Runs {
		facts.Runs[i].Event = strings.Repeat("e", 64)
		facts.Runs[i].UpdatedAt = now.Add(-48 * time.Hour)
		facts.Runs[i].ID = 9223372036854775807 - int64(i)
		facts.Runs[i].WorkflowID = 9223372036854775807
		facts.Runs[i].CheckSuiteID = 9223372036854775807
		facts.Runs[i].RunNumber = 9223372036854775807 - int64(i)
		facts.Runs[i].RunAttempt = 9223372036854775807
	}
	got, err := projectActionsDiagnostic(request, facts)
	raw, _ := json.Marshal(got)
	if err != nil || len(raw)+1 > actionsDiagnosticBytes || len(got.Runs) == 0 || len(got.Runs) >= 20 || got.Omitted != 20-len(got.Runs) || got.Scanned != 20 || got.Aged != 20 {
		t.Fatal("byte bound did not retain truthful compact facts", len(raw), got, err)
	}
	for i, row := range got.Runs {
		if row.ID != 9223372036854775788+int64(i) {
			t.Fatal("equal-time rows did not use stable identity ordering", got.Runs)
		}
	}
}

func TestActionsDiagnosticAgeUsesReportedObservationInstant(t *testing.T) {
	facts := diagnosticFacts("owner/repo", 801, 3)
	request := &actionsDiagnosticRequest{started: facts.ObservedAt.Add(-2 * time.Second), binding: actionsDiagnosticBinding{project: attemptProject, repository: "owner/repo", repositoryID: 801}, age: 1, limit: 1}
	// The first two runs cross the one-hour boundary during the scan;
	// their upstream flags therefore still reflect the younger start.
	facts.Runs[0].UpdatedAt, facts.Runs[0].Aged = facts.ObservedAt.Add(-time.Hour-time.Second), false
	facts.Runs[1].UpdatedAt, facts.Runs[1].Aged = facts.ObservedAt.Add(-time.Hour), false
	facts.Runs[2].UpdatedAt, facts.Runs[2].Aged = facts.ObservedAt.Add(-time.Hour+time.Nanosecond), false
	got, err := projectActionsDiagnostic(request, facts)
	if err != nil || got.ObservedAt != facts.ObservedAt.Format(time.RFC3339Nano) || got.Scanned != 3 || got.Aged != 2 || got.Omitted != 1 || len(got.Runs) != 1 || got.Runs[0].ID != facts.Runs[0].ID {
		t.Fatalf("rows and counts must use the observation cutoff: %+v %v", got, err)
	}
	facts.Runs[2].Aged = true
	if got, err := projectActionsDiagnostic(request, facts); err == nil || !reflect.DeepEqual(got, ActionsDiagnostic{}) {
		t.Fatalf("an impossible early-positive flag must still be rejected: %+v %v", got, err)
	}
}

func TestActionsDiagnosticCancelsUndequeuedPermit(t *testing.T) {
	f, scope, reader := diagnosticSetup(t)
	// Activate admission without starting workers so the queue cannot drain.
	f.e.startActionsDiagnostics()
	defer f.e.stopActionsDiagnostics()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := f.e.ObserveActionsDiagnostic(ctx, scope, 24, 10)
		result <- err
	}()
	deadline := time.After(time.Second)
	for len(f.e.actionsDiagnosticQueue) == 0 {
		select {
		case err := <-result:
			t.Fatalf("diagnostic did not enter queue: %v", err)
		case <-deadline:
			t.Fatal("diagnostic queue did not become ready")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("canceled call credited a result")
		}
	case <-time.After(time.Second):
		t.Fatal("queued caller did not return")
	}
	f.e.actionsDiagnosticMu.Lock()
	current, pending := f.e.actionsDiagnosticCurrent, len(f.e.actionsDiagnosticQueue)
	f.e.actionsDiagnosticMu.Unlock()
	if current != nil || pending != 0 || reader.scans.Load() != 0 {
		t.Fatal("cancellation stranded a permit or called the provider", pending)
	}
}

func TestActionsDiagnosticCancellationRetainsDequeuedPermitUntilFinish(t *testing.T) {
	f, _, _ := diagnosticSetup(t)
	e := f.e
	e.startActionsDiagnostics()
	defer e.stopActionsDiagnostics()
	request := &actionsDiagnosticRequest{result: make(chan actionsDiagnosticAnswer, 1)}
	e.actionsDiagnosticCurrent = request
	e.actionsDiagnosticQueue <- request
	owned := <-e.actionsDiagnosticQueue
	e.cancelQueuedActionsDiagnostic(request)
	if e.actionsDiagnosticCurrent != owned {
		t.Fatal("a caller released the worker-owned permit")
	}
	e.finishActionsDiagnostic(owned, actionsDiagnosticAnswer{})
	if e.actionsDiagnosticCurrent != nil {
		t.Fatal("worker completion did not release its permit")
	}
}

func TestStoppedActionsDiagnosticCannotReserveProject(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint("restart=", restart), func(t *testing.T) {
			f, scope, reader := diagnosticSetup(t)
			e := f.e
			binding, busy, err := e.actionsBinding(t.Context(), scope)
			if err != nil || busy {
				t.Fatalf("fixture binding busy=%t err=%v", busy, err)
			}
			e.startActionsDiagnostics()
			old := &actionsDiagnosticRequest{
				ctx: t.Context(), scope: scope, binding: binding, age: 24, result: make(chan actionsDiagnosticAnswer, 1),
			}
			e.actionsDiagnosticCurrent = old
			e.stopActionsDiagnostics()
			var current *actionsDiagnosticRequest
			if restart {
				e.startActionsDiagnostics()
				defer e.stopActionsDiagnostics()
				current = &actionsDiagnosticRequest{result: make(chan actionsDiagnosticAnswer, 1)}
				e.actionsDiagnosticCurrent = current
			}
			schedule := newSourceRefreshSchedule()
			// Model shutdown releasing a dequeued request before its worker
			// reaches reservation. A live context alone cannot prove ownership.
			e.collectActionsDiagnostic(t.Context(), map[string]TargetReader{binding.capability: reader}, schedule, old)
			if e.actionsDiagnosticCurrent != current || e.actionsDiagnosticProject != "" ||
				len(schedule.claim) != 0 || reader.scans.Load() != 0 {
				t.Fatal("stopped request reserved the project, dispatched the reader, or disrupted the replacement")
			}
		})
	}
}

func TestActionsDiagnosticYieldsToQueuedSourceRefresh(t *testing.T) {
	f, scope, reader := diagnosticSetup(t)
	receipt := refreshEnqueue(t, f, "queued-refresh-takes-priority", refreshRequest())
	f.e.startActionsDiagnostics()
	defer f.e.stopActionsDiagnostics()
	if _, err := f.e.ObserveActionsDiagnostic(t.Context(), scope, 24, 10); err == nil {
		t.Fatal("diagnostic took precedence over queued durable refresh")
	} else {
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "actions_diagnostic_busy" {
			t.Fatalf("wrong busy classification: %v", err)
		}
	}
	worked, err := f.e.refreshNext(t.Context(), map[string]TargetReader{"test-capability": reader})
	if err != nil || !worked || refreshRead(t, f, receipt.ID).State != "completed" || reader.scans.Load() != 0 {
		t.Fatalf("queued refresh did not retain priority: worked=%v error=%v", worked, err)
	}
}

func TestActionsDiagnosticYieldsToRefreshQueuedAfterAdmission(t *testing.T) {
	f, scope, reader := diagnosticSetup(t)
	e := f.e
	e.startActionsDiagnostics()
	defer e.stopActionsDiagnostics()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	schedule := newSourceRefreshSchedule()
	schedule.claim <- struct{}{}
	result := make(chan error, 1)
	go func() {
		_, err := e.ObserveActionsDiagnostic(ctx, scope, 24, 10)
		result <- err
	}()

	// Receiving the request proves ObserveActionsDiagnostic already admitted
	// it. Holding the scheduler claim prevents the reserved worker read.
	var request *actionsDiagnosticRequest
	select {
	case request = <-e.actionsDiagnosticQueue:
	case err := <-result:
		t.Fatalf("diagnostic exited before admission: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	readers := map[string]TargetReader{"test-capability": reader}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		e.collectActionsDiagnostic(ctx, readers, schedule, request)
	}()
	receipt := refreshEnqueue(t, f, "refresh-queued-after-diagnostic-admission", refreshRequest())
	<-schedule.claim

	select {
	case err := <-result:
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "actions_diagnostic_busy" {
			t.Fatalf("wrong busy classification: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	<-workerDone
	if reader.scans.Load() != 0 {
		t.Fatal("diagnostic reader ran despite the late refresh")
	}
	worked, err := e.refreshNext(ctx, readers)
	if err != nil || !worked || refreshRead(t, f, receipt.ID).State != "completed" {
		t.Fatalf("queued refresh did not complete: worked=%v error=%v", worked, err)
	}
}

type shutdownDiagnosticReader struct {
	actionsDiagnosticTestReader
	dispatches int
}

func (r *shutdownDiagnosticReader) ObserveActionsRunAttempt(context.Context, string, int64, int64, int64) (reviewprovider.ActionsRunObservation, error) {
	r.dispatches++
	return reviewprovider.ActionsRunObservation{}, errors.New("unexpected run reader dispatch")
}

func (r *shutdownDiagnosticReader) ReadActionsJobLog(context.Context, string, int64, int64, int64, int64) (reviewprovider.ActionsJobLog, error) {
	r.dispatches++
	return reviewprovider.ActionsJobLog{}, errors.New("unexpected log reader dispatch")
}

func TestCanceledWorkerDoesNotDispatchQueuedActionsDiagnostics(t *testing.T) {
	f, scope, _ := diagnosticSetup(t)
	binding, busy, err := f.e.actionsBinding(t.Context(), scope)
	if err != nil || busy {
		t.Fatalf("fixture binding busy=%t err=%v", busy, err)
	}
	reader := &shutdownDiagnosticReader{}
	reader.observe = func(context.Context, string, int64, time.Duration) (reviewprovider.ActionsLiveness, error) {
		reader.dispatches++
		return reviewprovider.ActionsLiveness{}, errors.New("unexpected liveness reader dispatch")
	}
	f.e.startActionsDiagnostics()
	defer f.e.stopActionsDiagnostics()
	readers := map[string]TargetReader{binding.capability: reader}
	for _, tc := range []struct {
		name     string
		run, job int64
	}{{"liveness", 0, 0}, {"attempt", 101, 0}, {"log", 0, 102}} {
		t.Run(tc.name, func(t *testing.T) {
			request := &actionsDiagnosticRequest{started: time.Now(), limit: 10, offset: -1, scanFrom: -1, ctx: t.Context(), scope: scope, binding: binding, age: 24,
				runID: tc.run, attempt: 1, jobID: tc.job, result: make(chan actionsDiagnosticAnswer, 1)}
			f.e.actionsDiagnosticCurrent = request
			schedule := newSourceRefreshSchedule()
			worker, stop := context.WithCancel(t.Context())
			stop()
			before := reader.dispatches
			// Directly model the queue case winning the select after stop.
			f.e.collectActionsDiagnostic(worker, readers, schedule, request)
			got := readImmediateActionsDiagnosticAnswer(t, request.result)
			var failure *core.Error
			if !errors.As(got.err, &failure) || failure.Code != "actions_diagnostic_unavailable" ||
				f.e.actionsDiagnosticCurrent != nil || len(schedule.claim) != 0 || reader.dispatches != before {
				t.Fatalf("shutdown leaked dispatch or reservation: result=%v dispatches=%d", got.err, reader.dispatches)
			}
			// Repeat with the identical setup and a live worker to prove each fake is reachable.
			request.result = make(chan actionsDiagnosticAnswer, 1)
			f.e.actionsDiagnosticCurrent = request
			f.e.collectActionsDiagnostic(t.Context(), readers, schedule, request)
			readImmediateActionsDiagnosticAnswer(t, request.result)
			if reader.dispatches != before+1 {
				t.Fatalf("live worker did not reach reader: dispatches=%d want=%d", reader.dispatches, before+1)
			}

		})
	}
}

type cancelOnReturnDiagnosticReader struct {
	*actionsDiagnosticTestReader
	cancel context.CancelFunc
	calls  int
}

func (r *cancelOnReturnDiagnosticReader) ObserveActionsRunAttempt(_ context.Context, repo string, id, run, attempt int64) (reviewprovider.ActionsRunObservation, error) {
	r.calls++
	r.cancel()
	return diagnosticRunFacts(repo, id, run, attempt), nil
}

func (r *cancelOnReturnDiagnosticReader) ReadActionsJobLog(_ context.Context, _ string, _, job, _, _ int64) (reviewprovider.ActionsJobLog, error) {
	r.calls++
	r.cancel()
	return reviewprovider.ActionsJobLog{JobID: job, TotalBytes: 48, NextOffset: -1, ResumeOffset: -1,
		Tail: []reviewprovider.ActionsJobLogLine{{Offset: 24, Text: "ordinary last line"}}}, nil
}

func TestActionsDiagnosticDoesNotPublishSuccessAfterProviderCancellation(t *testing.T) {
	for _, source := range []string{"worker", "caller"} {
		for _, mode := range []string{"liveness", "attempt", "log"} {
			t.Run(source+"/"+mode, func(t *testing.T) {
				f, scope, base := diagnosticSetup(t)
				binding, busy, err := f.e.actionsBinding(t.Context(), scope)
				if err != nil || busy {
					t.Fatalf("fixture binding busy=%t err=%v", busy, err)
				}
				worker, stopWorker := context.WithCancel(t.Context())
				defer stopWorker()
				caller, stopCaller := context.WithCancel(t.Context())
				defer stopCaller()
				cancel := stopWorker
				if source == "caller" {
					cancel = stopCaller
				}
				r := &cancelOnReturnDiagnosticReader{actionsDiagnosticTestReader: base, cancel: cancel}
				base.observe = func(_ context.Context, repo string, id int64, _ time.Duration) (reviewprovider.ActionsLiveness, error) {
					r.calls++
					r.cancel()
					return diagnosticFacts(repo, id, 2), nil
				}
				request := &actionsDiagnosticRequest{started: time.Now(), ctx: caller, scope: scope, binding: binding, age: 24, limit: 10,
					result: make(chan actionsDiagnosticAnswer, 1)}
				switch mode {
				case "attempt":
					request.runID, request.attempt = 50, 2
				case "log":
					request.jobID, request.offset, request.scanFrom = 51, -1, -1
				}
				f.e.startActionsDiagnostics()
				defer f.e.stopActionsDiagnostics()
				f.e.actionsDiagnosticCurrent = request
				schedule := newSourceRefreshSchedule()
				f.e.collectActionsDiagnostic(worker, map[string]TargetReader{binding.capability: r}, schedule, request)
				got := readImmediateActionsDiagnosticAnswer(t, request.result)
				var failure *core.Error
				if !errors.As(got.err, &failure) || failure.Code != "actions_diagnostic_unavailable" ||
					got.facts.RepositoryID != 0 || got.run.Run.ID != 0 || got.log.JobID != 0 ||
					r.calls != 1 || f.e.actionsDiagnosticCurrent != nil || f.e.actionsDiagnosticProject != "" || len(schedule.claim) != 0 {
					t.Fatalf("canceled request leaked results or reservations: %+v; calls=%d", got, r.calls)
				}
			})
		}
	}
}

func readImmediateActionsDiagnosticAnswer(t *testing.T, result <-chan actionsDiagnosticAnswer) actionsDiagnosticAnswer {
	t.Helper()
	select {
	case answer, ok := <-result:
		if !ok {
			t.Fatal("collector closed result without an answer")
		}
		return answer
	default:
		t.Fatal("collector returned without an answer")
		return actionsDiagnosticAnswer{}
	}
}
