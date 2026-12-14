package historycollect

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type collectionHTTPFixture struct {
	f               *collectionStoreFixture
	e               *Engine
	project, worker string
	server          *httptest.Server
}

func newCollectionHTTPFixture(t *testing.T, writeBudget ...time.Duration) *collectionHTTPFixture {
	t.Helper()
	f := newCollectionStoreFixture(t)
	p, w := f.project(t, "selected/repository")
	e := f.engine(t)
	e.Register(f.handler.(*http.ServeMux))
	h := &collectionHTTPFixture{f: f, e: e, project: p, worker: w}
	h.server = httptest.NewUnstartedServer(f.handler)
	h.server.Config.WriteTimeout = 5 * time.Second
	if len(writeBudget) != 0 {
		h.server.Config.WriteTimeout = writeBudget[0]
	}
	h.server.Start()
	t.Cleanup(h.server.Close)
	return h
}
func (h *collectionHTTPFixture) path() string {
	return "/api/v1/projects/" + h.project + "/history/collections"
}
func (h *collectionHTTPFixture) request(t *testing.T, method, path, key, body string, prefer ...string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(method, h.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+h.f.admin)
	r.Header.Set("X-FC-Instance", h.f.store.InstanceID())
	r.Header.Set("X-FC-Worker", h.worker)
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	for _, value := range prefer {
		r.Header.Add("Prefer", value)
	}
	return r
}
func collectionHTTPDo(t *testing.T, r *http.Request, status int) ([]byte, http.Header) {
	t.Helper()
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Do(r)
	if err != nil {
		t.Fatal("collection HTTP transport failed", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil || len(body) > 64<<10 || response.StatusCode != status {
		t.Fatalf("collection HTTP status=%d want=%d, read error=%v", response.StatusCode, status, err)
	}
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("collection response missing private cache policy")
	}
	return body, response.Header
}
func collectionHTTPReceipt(t *testing.T, body []byte) Receipt {
	t.Helper()
	var receipt Receipt
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &receipt) != nil || json.Unmarshal(body, &fields) != nil || len(fields) != 3 || !operationPattern.MatchString(receipt.ID) || receipt.State != "queued" || receipt.Revision != 1 || len(body) > 256 {
		t.Fatal("accepted response is not the original compact queued receipt")
	}
	return receipt
}

func TestCollectionHTTPDefaultWaitReturnsCommittedUsefulResult(t *testing.T) {
	for _, paused := range []bool{false, true} {
		name := "completed"
		if paused {
			name = "paused"
		}
		t.Run(name, func(t *testing.T) {
			h := newCollectionHTTPFixture(t)
			if paused {
				h.f.provider.repository.ID++
			}
			ctx, cancel := context.WithCancel(t.Context())
			done, err := h.e.Run(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); collectionJoin(t, done) }()
			body, headers := collectionHTTPDo(t, h.request(t, "POST", h.path(), "default-wait", `{"pull_numbers":[12]}`), 200)
			var operation Operation
			if json.Unmarshal(body, &operation) != nil || operation.State != name || headers.Get("Preference-Applied") != "wait=2" || !strings.Contains(headers.Get("Vary"), "Prefer") {
				t.Fatal("default wait did not return a useful terminal observation")
			}
			scope := h.f.scope(t, h.project, h.worker, h.f.admin)
			stored := collectionStoreRead(t, h.e, scope, operation.ID)
			if stored.Revision != operation.Revision || stored.PageCount != operation.PageCount || stored.State != operation.State {
				t.Fatal("terminal HTTP result preceded its durable commit")
			}
		})
	}
}

func TestCollectionHTTPObservationExpiryReturnsStoredReceipt(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	const key, selection = "ordinary-expiry", `{"pull_numbers":[12]}`
	start := time.Now()
	body, headers := collectionHTTPDo(t, h.request(t, "POST", h.path(), key, selection, "wait=1"), http.StatusAccepted)
	if time.Since(start) < time.Second || headers.Get("Preference-Applied") != "wait=1" {
		t.Fatal("the observation did not receive its normal wait window")
	}
	receipt := collectionHTTPReceipt(t, body)
	var stored string
	if err := h.f.store.DB().QueryRowContext(t.Context(), `SELECT response_json FROM receipts
	 WHERE operation='history.collect' AND key=? AND project_id=?`, key, h.project).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != stored {
		t.Fatal("expired POST did not return the exact committed receipt")
	}
	scope := h.f.scope(t, h.project, h.worker, h.f.admin)
	if operation := collectionStoreRead(t, h.e, scope, receipt.ID); operation.State != "queued" || operation.Revision != receipt.Revision {
		t.Fatalf("observation changed the queued operation: %+v", operation)
	}
	finished := collectionDrain(t, h.e, scope, receipt.ID)
	if finished.State != "completed" {
		t.Fatalf("ordinary collection after observation expiry did not complete: %+v", finished)
	}
	read, _ := collectionHTTPDo(t, h.request(t, "GET", h.path()+"/"+receipt.ID, "", "", "wait=0"), http.StatusOK)
	var operation Operation
	if err := json.Unmarshal(read, &operation); err != nil || operation.ID != receipt.ID ||
		operation.State != finished.State || operation.Revision != finished.Revision {
		t.Fatalf("GET did not observe the durable worker result: %+v, %v", operation, err)
	}
}

func TestCollectionHTTPCapacityFallbackReturnsOriginalReceipt(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	const selection = `{"pull_numbers":[12]}`
	body, _ := collectionHTTPDo(t, h.request(t, "POST", h.path(), "capacity-replay", selection, "wait=0"), 202)
	accepted := collectionHTTPReceipt(t, body)
	scope := h.f.scope(t, h.project, h.worker, h.f.admin)
	if op := collectionDrain(t, h.e, scope, accepted.ID); op.State != "completed" {
		t.Fatalf("ordinary collection did not complete: %+v", op)
	}
	// Model the existing principal wait capacity without starting eight
	// unrelated wait goroutines; the fallback reads the genuine operation.
	h.e.waitMu.Lock()
	h.e.principals[scope.PrincipalID] = 8
	h.e.waitMu.Unlock()
	replay, headers := collectionHTTPDo(t, h.request(t, "POST", h.path(), "capacity-replay", selection, "wait=1"), 202)
	if string(replay) != string(body) || headers.Get("Preference-Applied") != "wait=1" {
		t.Fatal("capacity fallback replaced the original receipt or preference")
	}
}

type collectionTerminalWitnessWriter struct {
	http.ResponseWriter
	onTerminal func()
}

func (w *collectionTerminalWitnessWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *collectionTerminalWitnessWriter) WriteHeader(status int) {
	if status == http.StatusOK {
		w.onTerminal()
	}
	w.ResponseWriter.WriteHeader(status)
}

func TestCollectionHTTPTerminalWaitSeesCommittedPage(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	scope := h.f.scope(t, h.project, h.worker, h.f.admin)
	terminalRead, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseRead := func() { releaseOnce.Do(func() { close(release) }) }
	h.f.provider.after = func(call stepCall) error {
		if call.resource == "issue_comments" {
			close(terminalRead)
			<-release
		}
		return nil
	}
	commitWaiting := observeCollectionWrite(t, h.e, "commit")
	type observation struct {
		status    int
		operation Operation
		err       error
	}
	observed := make(chan observation, 1)
	atWrite := make(chan observation, 1)
	witnessed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.f.handler.ServeHTTP(&collectionTerminalWitnessWriter{ResponseWriter: w, onTerminal: func() {
			var got observation
			// Read the receipt binding and terminal row in one SQLite snapshot,
			// before forwarding the response header to the actual server.
			got.err = h.f.store.DB().QueryRowContext(r.Context(), `SELECT c.id,c.state,c.revision,c.page_count
			 FROM receipts r JOIN history_collections c ON c.id=json_extract(r.response_json, '$.id')
			 WHERE r.operation='history.collect' AND r.key='terminal-commit' AND c.project_id=?`, h.project).
				Scan(&got.operation.ID, &got.operation.State, &got.operation.Revision, &got.operation.PageCount)
			atWrite <- got
		}}, r)
	}))
	defer func() { cancel(); witnessed.Close() }()
	request := h.request(t, "POST", h.path(), "terminal-commit", `{"pull_numbers":[12]}`, "wait=30").WithContext(ctx)
	request.URL.Host = witnessed.Listener.Addr().String()
	go func() {
		var got observation
		defer func() { observed <- got }()
		// Cover the setup and all stage limits (5s + 3s + 3s).
		response, err := (&http.Client{Timeout: 20 * time.Second}).Do(request)
		if err != nil {
			got.err = err
			return
		}
		defer response.Body.Close()
		got.status = response.StatusCode
		got.err = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&got.operation)
	}()
	collectionWaitPending(t, h.e)
	var accepted string
	if err := h.f.store.DB().QueryRowContext(ctx, `SELECT response_json FROM receipts
	 WHERE operation='history.collect' AND key='terminal-commit'`).Scan(&accepted); err != nil {
		t.Fatal(err)
	}
	receipt := collectionHTTPReceipt(t, []byte(accepted))

	worker, err := h.e.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { releaseRead(); cancel(); collectionJoin(t, worker) }()
	select {
	case <-terminalRead:
	case got := <-observed:
		t.Fatalf("POST returned before the terminal source read: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not reach its last ordinary capture")
	}
	// Keep real SQLite write admission unavailable after the last capture
	// is acquired. The existing contention hook proves the worker has
	// actually attempted the terminal write before we look at the POST.
	lock, err := h.f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, `UPDATE workers SET name=name WHERE project_id=? AND id=?`, h.project, h.worker); err != nil {
		t.Fatal(err)
	}
	releaseRead()
	select {
	case <-commitWaiting:
	case got := <-observed:
		t.Fatalf("POST returned before the terminal write could commit: %+v", got)
	case <-time.After(3 * time.Second):
		t.Fatal("terminal write did not reach writer contention")
	}
	before := collectionStoreRead(t, h.e, scope, receipt.ID)
	if before.State != "running" || before.PageCount != 3 {
		t.Fatalf("expected the three committed pages before terminal write: %+v", before)
	}
	select {
	case got := <-observed:
		t.Fatalf("POST returned while the terminal write was blocked: %+v", got)
	default:
	}
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-observed:
		if got.err != nil || got.status != http.StatusOK || got.operation.ID != receipt.ID ||
			got.operation.State != "completed" || got.operation.Revision != before.Revision+1 ||
			got.operation.PageCount != before.PageCount+1 {
			t.Fatalf("POST did not return the committed terminal observation: %+v", got)
		}
		select {
		case durable := <-atWrite:
			if durable.err != nil || durable.operation.ID != got.operation.ID ||
				durable.operation.State != got.operation.State || durable.operation.Revision != got.operation.Revision ||
				durable.operation.PageCount != got.operation.PageCount {
				t.Fatalf("terminal response did not match durable state at the server write: durable=%+v got=%+v", durable, got)
			}
		default:
			t.Fatal("terminal response was not witnessed at the server write")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("POST did not return after terminal commit")
	}
}

func TestCollectionHTTPReceiptReplayIsIndependentOfWaitAndLostResponse(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	var dropped atomic.Bool
	var admissions atomic.Int64
	drop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == h.path() {
			admissions.Add(1)
			if !dropped.Swap(true) {
				recorded := httptest.NewRecorder()
				h.f.handler.ServeHTTP(recorded, r)
				if recorded.Code != 202 {
					t.Error("lost-response fixture did not actually accept the action")
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
		}
		h.f.handler.ServeHTTP(w, r)
	}))
	defer drop.Close()
	r := h.request(t, "POST", h.path(), "recover-original", `{"pull_numbers":[47]}`, "wait=0")
	r.URL.Scheme, r.URL.Host = "http", strings.TrimPrefix(drop.URL, "http://")
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	defer client.CloseIdleConnections()
	response, err := client.Do(r)
	if response != nil {
		response.Body.Close()
	}
	if err == nil || admissions.Load() != 1 {
		t.Fatal("response loss was not a single accepted request")
	}
	var original string
	if err := h.f.store.DB().QueryRow(`SELECT response_json FROM receipts WHERE operation='history.collect' AND key='recover-original'`).Scan(&original); err != nil {
		t.Fatal("accepted lost response was not committed", err)
	}
	body, headers := collectionHTTPDo(t, h.request(t, "POST", h.path(), "recover-original", `{"pull_numbers":[47]}`, "wait=0"), 202)
	receipt := collectionHTTPReceipt(t, body)
	if strings.TrimSpace(string(body)) != original || headers.Get("Preference-Applied") != "wait=0" {
		t.Fatal("exact retry did not recover the original receipt")
	}
	canceled, _ := collectionHTTPDo(t, h.request(t, "POST", h.path()+"/"+receipt.ID+"/cancel", "explicit-cancel", `{"expected_revision":1}`), 200)
	var cancelReceipt Receipt
	if json.Unmarshal(canceled, &cancelReceipt) != nil || cancelReceipt.ID != receipt.ID || cancelReceipt.State != "canceled" || cancelReceipt.Revision != 2 {
		t.Fatal("explicit HTTP cancellation did not return its committed receipt")
	}
	before := collectionStoreRows(t, h.f)
	body, headers = collectionHTTPDo(t, h.request(t, "POST", h.path(), "recover-original", `{"pull_numbers":[47]}`, "wait=900"), 200)
	var operation Operation
	if json.Unmarshal(body, &operation) != nil || operation.ID != receipt.ID || operation.State != "canceled" || headers.Get("Preference-Applied") != "wait=900" {
		t.Fatal("wait preference changed action identity")
	}
	body, _ = collectionHTTPDo(t, h.request(t, "POST", h.path(), "recover-original", `{"pull_numbers":[47]}`, "wait=0"), 202)
	if strings.TrimSpace(string(body)) != original || before != collectionStoreRows(t, h.f) || len(h.f.provider.calls) != 0 {
		t.Fatal("replay rewrote the original receipt or invoked provider work")
	}
}

func TestCollectionHTTPAdmissionErrorsAreProviderFreeAndAtomic(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	for _, tc := range []struct {
		name, suffix, key, body string
		prefer                  []string
	}{
		{"duplicate-prefer", "", "key", `{"pull_numbers":[47]}`, []string{"wait=0", "wait=1"}},
		{"malformed-prefer", "", "key", `{"pull_numbers":[47]}`, []string{"wait=01"}},
		{"query", "?wait=0", "key", `{"pull_numbers":[47]}`, []string{"wait=0"}},
		{"duplicate-json", "", "key", `{"pull_numbers":[47],"pull_numbers":[12]}`, []string{"wait=0"}},
		{"unknown-input", "", "key", `{"pull_numbers":[47],"apply":true}`, []string{"wait=0"}},
		{"duplicate-selection", "", "key", `{"pull_numbers":[47,47]}`, []string{"wait=0"}},
		{"missing-key", "", "", `{"pull_numbers":[47]}`, []string{"wait=0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := collectionStoreRows(t, h.f)
			collectionHTTPDo(t, h.request(t, "POST", h.path()+tc.suffix, tc.key, tc.body, tc.prefer...), 400)
			if before != collectionStoreRows(t, h.f) || len(h.f.provider.calls) != 0 {
				t.Fatal("invalid request changed admission/provider state")
			}
		})
	}
}

func TestCollectionHTTPCurrentAuthorityCookieAndProjectIsolation(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	writer, _ := collectionGrant(t, h.f, h.project, h.worker, `["read","write"]`)
	reader, _ := collectionGrant(t, h.f, h.project, h.worker, `["read"]`)
	requestAs := func(token, method, path, key, body string) *http.Request {
		r := h.request(t, method, path, key, body, "wait=0")
		if token == "" {
			r.Header.Del("Authorization")
		} else {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return r
	}
	const selection = `{"pull_numbers":[47,12]}`
	body, _ := collectionHTTPDo(t, requestAs(writer, "POST", h.path(), "one", selection), 202)
	id := collectionHTTPReceipt(t, body).ID
	path := h.path() + "/" + id
	collectionAdvance(t, h.e)
	collectionStorePause(t, h.f, id)
	collectionHTTPDo(t, requestAs(writer, "GET", path, "", ""), 200)
	body, _ = collectionHTTPDo(t, requestAs(writer, "GET", path+"/pages", "", ""), 200)
	var list PageList
	if json.Unmarshal(body, &list) != nil || len(list.Items) != 1 {
		t.Fatal("writer did not receive the retained page list")
	}
	page := "/pages/" + list.Items[0].ID
	body, _ = collectionHTTPDo(t, requestAs(writer, "GET", path+page, "", ""), 200)
	var capture Capture
	if json.Unmarshal(body, &capture) != nil || capture.PullNumber != 47 || capture.Resource != "pull" || len(capture.Facts) == 0 {
		t.Fatal("writer did not receive the selected capture")
	}
	collectionHTTPDo(t, requestAs(writer, "POST", path+"/resume", "resume", `{"expected_revision":4}`), 200)
	collectionHTTPDo(t, requestAs(writer, "POST", path+"/cancel", "cancel", `{"expected_revision":5}`), 200)
	collectionHTTPDo(t, requestAs(writer, "GET", path+page, "", ""), 200)

	other, otherWorker := h.f.project(t, "other/repository")
	otherWriter, _ := collectionGrant(t, h.f, other, otherWorker, `["read","write"]`)
	session := strings.Repeat("b", 32)
	cookie := h.f.request(t, "POST", "/api/v1/projects/"+h.project+"/browser-session", h.f.admin, "", `{"session_id":"`+session+`"}`, 200)
	before := collectionStoreRows(t, h.f)
	for _, suffix := range []string{"", "/pages", page} {
		collectionHTTPDo(t, requestAs(reader, "GET", path+suffix, "", ""), 403)
		collectionHTTPDo(t, requestAs(otherWriter, "GET", path+suffix, "", ""), 403)
		foreign := requestAs(otherWriter, "GET", "/api/v1/projects/"+other+"/history/collections/"+id+suffix, "", "")
		foreign.Header.Set("X-FC-Worker", otherWorker)
		collectionHTTPDo(t, foreign, 404)
	}
	collectionHTTPDo(t, requestAs("", "GET", path+page, "", ""), 401)
	collectionHTTPDo(t, requestAs(reader, "POST", h.path(), "reader", selection), 403)
	for _, action := range []string{"resume", "cancel"} {
		collectionHTTPDo(t, requestAs(reader, "POST", path+"/"+action, "reader", `{"expected_revision":5}`), 403)
	}
	r := requestAs("", "GET", path+page, "", "")
	r.Header.Set("X-FC-Browser-Session", session)
	for _, c := range cookie.Result().Cookies() {
		r.AddCookie(c)
	}
	collectionHTTPDo(t, r, 403)
	if before != collectionStoreRows(t, h.f) || len(h.f.provider.calls) != 2 {
		t.Fatal("rejected authority altered acquisition rows or invoked providers")
	}
}

func TestCollectionHTTPLifetimePOSTPreservesReceiptOnlyWithCurrentAuthority(t *testing.T) {
	for _, kind := range []string{"authorized", "revoked", "read-failed"} {
		t.Run(kind, func(t *testing.T) {
			h := newCollectionHTTPFixture(t)
			lifetime, cancel := context.WithCancel(context.Background())
			defer cancel()
			h.e.waitLifetime = lifetime
			request := h.request(t, "POST", h.path(), "shutdown-receipt", `{"pull_numbers":[47]}`, "wait=900")
			type result struct {
				response *http.Response
				err      error
			}
			done := make(chan result, 1)
			go func() {
				response, err := (&http.Client{Timeout: 4 * time.Second}).Do(request)
				done <- result{response, err}
			}()
			collectionWaitPending(t, h.e)
			var original string
			if err := h.f.store.DB().QueryRow(`SELECT response_json FROM receipts WHERE operation='history.collect' AND key='shutdown-receipt'`).Scan(&original); err != nil {
				t.Fatal(err)
			}
			before := collectionStoreRows(t, h.f)
			switch kind {
			case "revoked":
				if _, err := h.f.store.DB().Exec(`UPDATE credentials SET revoked=1 WHERE is_admin=1`); err != nil {
					t.Fatal(err)
				}
			case "read-failed":
				if err := h.f.store.Close(); err != nil {
					t.Fatal(err)
				}
			}
			cancel()
			select {
			case got := <-done:
				if got.err != nil {
					t.Fatal("lifetime POST transport failed", got.err)
				}
				defer got.response.Body.Close()
				data, err := io.ReadAll(io.LimitReader(got.response.Body, 64<<10))
				if err != nil {
					t.Fatal(err)
				}
				if kind == "authorized" {
					receipt := collectionHTTPReceipt(t, data)
					if got.response.StatusCode != 202 || strings.TrimSpace(string(data)) != original || receipt.State != "queued" || strings.Contains(string(data), "outcome_unknown") {
						t.Fatal("shutdown did not return exact known accepted receipt")
					}
					// Losing that response is recoverable under the same key even while the
					// observer lifetime is ended. No provider work or new receipt is needed.
					replay, _ := collectionHTTPDo(t, h.request(t, "POST", h.path(), "shutdown-receipt", `{"pull_numbers":[47]}`, "wait=0"), 202)
					if strings.TrimSpace(string(replay)) != original {
						t.Fatal("lost-output retry changed original receipt")
					}
				} else {
					want := 401
					if kind == "read-failed" {
						want = 500
					}
					var envelope map[string]json.RawMessage
					var failure map[string]json.RawMessage
					var details map[string]json.RawMessage
					var accepted Receipt
					var id string
					var unknown bool
					if got.response.StatusCode != want ||
						json.Unmarshal(data, &envelope) != nil || len(envelope) != 2 || len(envelope["request_id"]) == 0 ||
						json.Unmarshal(envelope["error"], &failure) != nil || len(failure) != 3 || len(failure["code"]) == 0 || len(failure["message"]) == 0 ||
						json.Unmarshal(failure["details"], &details) != nil || len(details) != 2 ||
						json.Unmarshal(details["outcome_unknown"], &unknown) != nil || !unknown ||
						json.Unmarshal(details["operation_id"], &id) != nil ||
						json.Unmarshal([]byte(original), &accepted) != nil || id != accepted.ID {
						t.Fatal("shutdown did not return only the safe error envelope and operation reference", got.response.StatusCode)
					}
				}
			case <-time.After(time.Second):
				t.Fatal("lifetime failed to detach committed HTTP POST")
			}
			collectionWaitCount(t, h.e, 0)
			if kind == "read-failed" {
				// Receiving a body does not join the handler and its deferred read transaction.
				// Model restart only after the old HTTP owner has finished shutting down.
				h.server.Close()
				closedCtx, stop := context.WithTimeout(t.Context(), time.Second)
				defer stop()
				if err := collectionWaitDatabaseClosed(closedCtx, h.f.store.DB()); err != nil {
					t.Fatal("old HTTP database connections did not finish closing", err)
				}
				h.f.open(t)
			}
			if before != collectionStoreRows(t, h.f) || len(h.f.provider.calls) != 0 {
				t.Fatal("observer shutdown changed accepted work, captures, receipts or events")
			}
		})
	}
}

// A canceled transaction may already be marked done while database/sql's
// asynchronous rollback still owns its driver connection. Joining the HTTP
// handler is not a join of that cleanup. Wait for actual pool closure before
// modeling a process restart; never retry or suppress a new store's errors.
func collectionWaitDatabaseClosed(ctx context.Context, db *sql.DB) error {
	for db.Stats().OpenConnections != 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		timer := time.NewTimer(time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

func TestCollectionRestartWaitsForClosedDatabaseConnections(t *testing.T) {
	f := newCollectionStoreFixture(t)
	db := f.store.DB()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	if db.Stats().OpenConnections == 0 {
		t.Fatal("fixture did not retain the old driver connection")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := collectionWaitDatabaseClosed(ctx, db); !errors.Is(err, context.Canceled) {
		t.Fatalf("unfinished closure was not bounded by cancellation: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := collectionWaitDatabaseClosed(ctx, db); err != nil {
		t.Fatal(err)
	}
	f.open(t)
}

func TestArchivedHistoryKeepsWriterStatusPagesAndCapture(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	writer, _ := collectionGrant(t, h.f, h.project, h.worker, `["read","write"]`)
	asWriter := func(method, path, key, body string) *http.Request {
		r := h.request(t, method, path, key, body, "wait=0")
		r.Header.Set("Authorization", "Bearer "+writer)
		return r
	}
	body, _ := collectionHTTPDo(t, asWriter(http.MethodPost, h.path(), "start", `{"pull_numbers":[47,12]}`), 202)
	id := collectionHTTPReceipt(t, body).ID
	path := h.path() + "/" + id
	collectionAdvance(t, h.e)
	h.f.request(t, http.MethodPost, "/api/v1/projects/"+h.project+"/archive", h.f.admin, "", `{}`, 200)
	collectionHTTPDo(t, asWriter(http.MethodGet, path, "", ""), 200)
	body, _ = collectionHTTPDo(t, asWriter(http.MethodGet, path+"/pages", "", ""), 200)
	var list PageList
	if json.Unmarshal(body, &list) != nil || len(list.Items) != 1 {
		t.Fatal("retained archive list did not contain its captured page")
	}
	body, _ = collectionHTTPDo(t, asWriter(http.MethodGet, path+"/pages/"+list.Items[0].ID, "", ""), 200)
	var capture Capture
	if json.Unmarshal(body, &capture) != nil || capture.PullNumber != 47 || len(capture.Facts) == 0 {
		t.Fatal("archived read did not return its retained capture")
	}
}

type captureDeadlineWitness struct {
	http.ResponseWriter
	extensions chan<- time.Duration
}

func (w captureDeadlineWitness) SetWriteDeadline(deadline time.Time) error {
	err := http.NewResponseController(w.ResponseWriter).SetWriteDeadline(deadline)
	if err == nil {
		w.extensions <- time.Until(deadline)
	}
	return err
}

func TestCaptureHTTPHasDedicatedWriteBudget(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	body, _ := collectionHTTPDo(t, h.request(t, "POST", h.path(), "capture-budget", `{"pull_numbers":[47]}`, "wait=0"), 202)
	path := h.path() + "/" + collectionHTTPReceipt(t, body).ID
	collectionAdvance(t, h.e)

	const ordinaryWriteBudget = 10 * time.Second // fcd's default
	extensions := make(chan time.Duration, 4)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.f.handler.ServeHTTP(captureDeadlineWitness{w, extensions}, r)
	}))
	server.Config.WriteTimeout = ordinaryWriteBudget
	server.Start()
	t.Cleanup(server.Close)
	get := func(path string) []byte {
		t.Helper()
		r := h.request(t, "GET", path, "", "")
		r.URL.Host = strings.TrimPrefix(server.URL, "http://")
		data, _ := collectionHTTPDo(t, r, 200)
		return data
	}
	get(path)
	select {
	case remaining := <-extensions:
		if remaining <= 0 || remaining > 5*time.Second {
			t.Fatalf("ordinary status lost its existing wait=0 deadline: %v", remaining)
		}
	default:
		t.Fatal("ordinary status did not establish its existing deadline")
	}
	var list PageList
	if err := json.Unmarshal(get(path+"/pages"), &list); err != nil || len(list.Items) != 1 {
		t.Fatal("ordinary page list did not return the capture", err)
	}
	select {
	case ordinary := <-extensions:
		t.Fatalf("ordinary list route changed the write deadline: %v", ordinary)
	default:
	}

	var capture Capture
	if err := json.Unmarshal(get(path+"/pages/"+list.Items[0].ID), &capture); err != nil || capture.PullNumber != 47 || len(capture.Facts) == 0 {
		t.Fatal("capture route did not return the validated capture", err)
	}
	select {
	case remaining := <-extensions:
		if remaining <= ordinaryWriteBudget || remaining > 20*time.Second {
			t.Fatalf("capture write deadline is outside its dedicated budget: %v", remaining)
		}
	default:
		t.Fatal("capture route did not extend its real HTTP write deadline")
	}
}

func TestCollectionHTTPExplainsPageLimitAndRequiredRevision(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	queued, _ := collectionHTTPDo(t, h.request(t, "POST", h.path(), "ordinary-collect", `{"pull_numbers":[47]}`, "wait=0"), 202)
	id := collectionHTTPReceipt(t, queued).ID
	for _, limit := range []string{"101", "01"} {
		body, _ := collectionHTTPDo(t, h.request(t, "GET", h.path()+"/"+id+"/pages?limit="+limit, "", ""), 400)
		if !strings.Contains(string(body), "limit as an integer from 1 to 100") {
			t.Fatalf("unhelpful page limit error: %s", body)
		}
	}
	body, _ := collectionHTTPDo(t, h.request(t, "POST", h.path()+"/"+id+"/cancel", "ordinary-cancel", `{}`), 400)
	if !strings.Contains(string(body), "send it as expected_revision") {
		t.Fatalf("unhelpful missing revision error: %s", body)
	}
}

func TestCollectionChangeReservesWriteBudgetAfterValidation(t *testing.T) {
	h := newCollectionHTTPFixture(t)
	body, _ := collectionHTTPDo(t, h.request(t, "POST", h.path(), "change-budget-seed", `{"pull_numbers":[47]}`, "wait=0"), 202)
	path := h.path() + "/" + collectionHTTPReceipt(t, body).ID
	extensions := make(chan time.Duration, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.f.handler.ServeHTTP(captureDeadlineWitness{w, extensions}, r)
	}))
	t.Cleanup(server.Close)
	cancel := h.request(t, "POST", path+"/cancel", "cancel-budget", `{"expected_revision":1}`)
	cancel.URL.Host = strings.TrimPrefix(server.URL, "http://")
	collectionHTTPDo(t, cancel, 200)
	select {
	case remaining := <-extensions:
		if remaining <= 4*time.Second || remaining > 5*time.Second {
			t.Fatalf("change write deadline is outside its dedicated budget: %v", remaining)
		}
	default:
		t.Fatal("change did not reserve response time")
	}
}
