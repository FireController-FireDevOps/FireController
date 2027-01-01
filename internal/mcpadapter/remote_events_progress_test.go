package mcpadapter

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestEventProgressFullSuppressedPageHasContinuation(t *testing.T) {
	items := make([]core.ConnectorAttention, eventPageLimit)
	for i := range items {
		items[i] = core.ConnectorAttention{Sequence: int64(i + 1), Kind: "message", Sender: "worker"}
	}
	if pending, more := pendingEventPage(items, "worker"); len(pending) != 0 || !more {
		t.Fatalf("full suppressed page: pending=%d more=%v", len(pending), more)
	}
	items = append(items, core.ConnectorAttention{Sequence: eventPageLimit + 1, Kind: "message", Sender: "peer"})
	if pending, more := pendingEventPage(items[eventPageLimit:], "worker"); len(pending) != 1 || more || pending[0].Sequence != eventPageLimit+1 {
		t.Fatalf("next short page: pending=%v more=%v", pending, more)
	}
}

func TestEventProgressRetriesOnlyTheSameCursor(t *testing.T) {
	key := core.ConnectorEventKey{CredentialID: "fixture-owner", ID: "fixture-subscription", CreationID: "fixture-creation"}
	var attempts int
	committed := commitEventPosition(t.Context(), 0, key, 17, func(_ context.Context, got core.ConnectorEventKey, after int64) (bool, error) {
		attempts++
		if got != key || after != 17 {
			t.Fatalf("cursor operation changed: position=%d", after)
		}
		if attempts == 1 {
			return false, errors.New("temporary storage failure")
		}
		return true, nil
	})
	if !committed || attempts != 2 {
		t.Fatalf("committed=%v attempts=%d", committed, attempts)
	}
}

func TestEventProgressStopsOnMissingOrCanceledCreation(t *testing.T) {
	var attempts int
	if commitEventPosition(t.Context(), 0, core.ConnectorEventKey{}, 17, func(context.Context, core.ConnectorEventKey, int64) (bool, error) {
		attempts++
		return false, nil
	}) || attempts != 1 {
		t.Fatal("missing creation did not stop progress")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if commitEventPosition(ctx, time.Hour, core.ConnectorEventKey{}, 17, func(context.Context, core.ConnectorEventKey, int64) (bool, error) {
		attempts++
		cancel()
		return false, errors.New("temporary storage failure")
	}) || attempts != 2 {
		t.Fatal("cancellation did not stop progress")
	}
}

func TestEventIdleDelayKeepsUnwatchedDiscoveryWithinOrdinarySettleBudget(t *testing.T) {
	if got := eventIdleDelay(nil); got <= 0 || got+eventSettle > eventSettleCap {
		t.Fatalf("unwatched check %v plus quiet period should fit within %v", got, eventSettleCap)
	}
	if got := eventIdleDelay(make(chan struct{})); got != eventIdleRecheck {
		t.Fatalf("watched event polling changed: %v", got)
	}
}

type ordinaryEventResponseBody struct {
	*strings.Reader
	closed bool
}

func (b *ordinaryEventResponseBody) Close() error {
	b.closed = true
	return nil
}

func TestEventAcknowledgmentReadsBodyOnlyForVerification(t *testing.T) {
	body := &ordinaryEventResponseBody{Reader: strings.NewReader("ordinary accepted response")}
	if status, err := eventCallbackResponse(&http.Response{StatusCode: http.StatusAccepted, Body: body}, nil); status != http.StatusAccepted || err != nil || !body.closed || body.Len() != len("ordinary accepted response") {
		t.Fatalf("unexpected ordinary acknowledgment: status=%d error=%v closed=%v remaining=%d", status, err, body.closed, body.Len())
	}
	verification := &ordinaryEventResponseBody{Reader: strings.NewReader(`{"challenge":"ordinary"}`)}
	var response []byte
	if status, err := eventCallbackResponse(&http.Response{StatusCode: http.StatusOK, Body: verification}, &response); status != http.StatusOK || err != nil || !verification.closed || string(response) != `{"challenge":"ordinary"}` {
		t.Fatalf("verification did not use its response body: status=%d error=%v closed=%v", status, err, verification.closed)
	}
}

func TestEventReadyJobKeepsAttentionWhenRecipientCompletedPrerequisite(t *testing.T) {
	items := []core.ConnectorAttention{
		{Sequence: 1, Kind: "message", Sender: "worker"},
		{Sequence: 2, Kind: "job_ready", Sender: "worker"},
		{Sequence: 3, Kind: "message", Sender: "peer"},
	}
	pending, _ := pendingEventPage(items, "worker")
	if len(pending) != 2 || pending[0].Sequence != 2 || pending[1].Sequence != 3 {
		t.Fatalf("ordinary ready job or incoming message lost: %v", pending)
	}
}

func TestEventsProtocolAcceptsMatchingModernAndOrdinaryLegacy(t *testing.T) {
	if !matchingEventProtocolVersion("2026-07-28", []byte(`{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`)) {
		t.Fatal("ordinary matching modern event version refused")
	}
	if !matchingEventProtocolVersion("2025-11-25", []byte(`{}`)) || !matchingEventProtocolVersion("", nil) {
		t.Fatal("ordinary legacy events were changed")
	}
}

func TestEventBurstObservesOnlyNewEligibleSequence(t *testing.T) {
	now := time.Unix(1, 0)
	var clock eventBurstClock
	clock.observe(now, 42)
	clock.observe(now.Add(18*time.Second), 42) // Ordinary hint with no new eligible row.
	if !clock.due(20*time.Second, 60*time.Second).Equal(now.Add(20 * time.Second)) {
		t.Fatal("unchanged attention must not extend quiet time")
	}
	clock.observe(now.Add(19*time.Second), 43) // Newly visible on timer or hint.
	if !clock.due(20*time.Second, 60*time.Second).Equal(now.Add(39 * time.Second)) {
		t.Fatal("new eligible attention must receive a full quiet period")
	}
	clock.observe(now.Add(55*time.Second), 44)
	if !clock.due(20*time.Second, 60*time.Second).Equal(now.Add(60 * time.Second)) {
		t.Fatal("a busy burst must retain its first observation cap")
	}
}

func TestEventDispatcherDeliversAfterStoredSuppressedPageWithoutHint(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := jobs.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err = store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	admin, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	handler := server.New(store, server.WithRepositoryResolver(func(_ context.Context, repo string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: repo}, nil
	}))
	setup := func(path string, body any) string {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(encoded))).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(admin)))
		req.Header.Set("Idempotency-Key", core.NewID("fixture"))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var value struct{ ID string }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &value) != nil || value.ID == "" {
			t.Fatalf("could not provision ordinary test fixture: status %d", w.Code)
		}
		return value.ID
	}
	project := setup("/api/v1/projects", map[string]string{"name": "fixture", "repository": "example/fixture"})
	path := "/api/v1/projects/" + project
	worker := setup(path+"/workers", map[string]string{"name": "Worker"})
	peer := setup(path+"/workers", map[string]string{"name": "Peer"})
	token := core.NewID("synthetic")
	digest := sha256.Sum256([]byte(token))
	setup(path+"/credentials", map[string]any{"token_sha256": hex.EncodeToString(digest[:]), "permissions": []string{"read"}, "connector_worker_id": worker})
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+token)
	access, bearer, err := store.AuthenticateConnector(req)
	if err != nil {
		t.Fatal(err)
	}
	target, err := store.ConnectorEventTarget(ctx, bearer, access.ExpectedIdentity(), project, worker)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := store.SaveConnectorEventSubscription(ctx, core.ConnectorEventSubscription{
		ID: "sub_progress_fixture", CredentialID: target.CredentialID, PrincipalID: target.PrincipalID,
		ProjectID: target.ProjectID, WorkerID: target.WorkerID, Name: attentionEvent, Arguments: "{}",
		CallbackURL: "https://unused.example.test/fixture", Secret: "whsec_" + base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")),
		ExpiresAt: time.Now().Add(time.Hour),
	}, target)
	if err != nil {
		t.Fatal(err)
	}
	var peerSequence int64
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		scope := core.Scope{ProjectID: project, PrincipalID: target.PrincipalID, WorkerID: worker}
		for i := 0; i < eventPageLimit; i++ {
			if err := core.AppendEvent(ctx, tx, scope, "message.sent", fmt.Sprintf("ordinary-self-%d", i), 1, map[string]string{
				"recipient_worker_id": worker, "sender_worker_id": worker,
			}); err != nil {
				return err
			}
		}
		peerSequence, err = core.AppendEventSequence(ctx, tx, scope, "message.sent", "ordinary-peer", 1, map[string]string{
			"recipient_worker_id": worker, "sender_worker_id": peer,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if items, _, paused, err := store.ConnectorWorkerAttention(ctx, sub, eventPageLimit); err != nil || paused || len(items) != eventPageLimit {
		t.Fatalf("ordinary retained page fixture not ready: items=%d paused=%v err=%v", len(items), paused, err)
	}
	var occurrence string
	if err := store.DB().QueryRowContext(ctx, "SELECT created_at FROM events WHERE sequence=?", peerSequence).Scan(&occurrence); err != nil {
		t.Fatal(err)
	}
	// Existing rows predate the watcher. No new database event arrives to wake it.
	d := newEventDispatcher(ctx, store)
	defer d.close()
	d.settle, d.settleCap = 0, 0
	dispatchTime := time.Now().Add(10 * time.Minute)
	d.now = func() time.Time { return dispatchTime }
	deliveries := make(chan []byte, 2)
	d.client = &http.Client{Transport: verifierTransport(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		select {
		case deliveries <- body:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return &http.Response{StatusCode: http.StatusAccepted, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	d.ensure(sub.Key())
	deadline := time.After(3 * time.Second)
	select {
	case body := <-deliveries:
		var got struct {
			Timestamp string
			Data      struct {
				Messages int
				IDs      []string `json:"message_ids"`
			}
		}
		if err := json.Unmarshal(body, &got); err != nil || got.Timestamp != occurrence || got.Data.Messages != 1 || len(got.Data.IDs) != 1 || got.Data.IDs[0] != "ordinary-peer" {
			t.Fatalf("ordinary peer delivery after suppressed page was incorrect: %v", err)
		}
	case <-deadline:
		t.Fatal("peer delivery needed another hint")
	}
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		current, found, err := store.ConnectorEventSubscription(ctx, sub.Key())
		if err != nil || !found {
			t.Fatal("ordinary subscription lost", err)
		}
		if current.After == peerSequence {
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("ordinary delivery did not settle its exact stored cursor")
		}
	}
	d.close()
	current, found, err := store.ConnectorEventSubscription(ctx, sub.Key())
	if err != nil || !found {
		t.Fatal("ordinary subscription missing after settlement", err)
	}
	appendMessages := func(prefix, sender string, count int) int64 {
		t.Helper()
		var sequence int64
		if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			scope := core.Scope{ProjectID: project, PrincipalID: target.PrincipalID, WorkerID: sender}
			for i := range count {
				var err error
				sequence, err = core.AppendEventSequence(ctx, tx, scope, "message.sent", fmt.Sprintf("%s-%d", prefix, i), 1,
					map[string]string{"recipient_worker_id": worker, "sender_worker_id": sender})
				if err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	firstPage := appendMessages("page-peer", peer, eventPageLimit)
	items, head, latest, paused, err := store.ConnectorWorkerAttentionWithLatest(ctx, current, eventPageLimit)
	if err != nil || paused || len(items) != eventPageLimit || head != firstPage || latest != firstPage {
		t.Fatalf("initial full page: items=%d head=%d latest=%d paused=%v err=%v", len(items), head, latest, paused, err)
	}
	burst := eventBurstClock{}
	burst.observe(dispatchTime, latest)
	later := appendMessages("later-peer", peer, 1)
	appendMessages("later-self", worker, 1)
	items, head, latest, paused, err = store.ConnectorWorkerAttentionWithLatest(ctx, current, eventPageLimit)
	if err != nil || paused || len(items) != eventPageLimit || head != firstPage || latest != later {
		t.Fatalf("late eligible attention: items=%d head=%d latest=%d paused=%v err=%v", len(items), head, latest, paused, err)
	}
	burst.observe(dispatchTime.Add(19*time.Second), latest)
	if got := burst.due(20*time.Second, 60*time.Second); !got.Equal(dispatchTime.Add(39 * time.Second)) {
		t.Fatal("late eligible attention did not extend quiet time", got)
	}
	pending := d.buildPendingEvent(ctx, current, items, head, true)
	if ok, err := store.StageConnectorEventPending(ctx, current.Key(), pending); err != nil || !ok {
		t.Fatal("could not stage ordinary retained page", err)
	}
	if live, err := store.AdvanceConnectorEventSubscription(ctx, current.Key(), later); err != nil || !live {
		t.Fatal("an ordinary pending page does not remove the live creation", err)
	}
	if frozen, present, err := store.ConnectorEventPending(ctx, current.Key()); err != nil || !present || frozen != pending {
		t.Fatal("deferred cursor movement did not preserve the pending page", err)
	}

	delivery := newEventDispatcher(ctx, store)
	defer delivery.close()
	delivery.now = func() time.Time { return dispatchTime }
	var updated core.ConnectorEventSubscription
	var renewalErr error
	calls := 0
	delivery.client = &http.Client{Transport: verifierTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		r.Body.Close()
		renewal := current
		renewal.ExpiresAt = renewal.ExpiresAt.Add(time.Hour)
		updated, renewalErr = store.SaveConnectorEventSubscription(ctx, renewal, target)
		return &http.Response{StatusCode: http.StatusGone, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	attemptCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if !delivery.deliverPending(attemptCtx, current, pending) || calls != 1 || renewalErr != nil ||
		updated.Key() != current.Key() || updated.DeliveryRevision <= current.DeliveryRevision {
		t.Fatalf("terminal result did not preserve the fresh renewal after one attempt: calls=%d err=%v", calls, renewalErr)
	}
	if ok, err := store.SettleConnectorEventPending(ctx, current.Key(), pending); err != nil || !ok {
		t.Fatal("could not settle the exact rejected burst", err)
	}
	current, found, err = store.ConnectorEventSubscription(ctx, current.Key())
	if err != nil || !found || current.After != head || current.DeliveryRevision != updated.DeliveryRevision || !current.ExpiresAt.Equal(updated.ExpiresAt) {
		t.Fatal("terminal completion altered the renewed subscription", err)
	}

	items, head, _, paused, err = store.ConnectorWorkerAttentionWithLatest(ctx, current, eventPageLimit)
	items, full := pendingEventPage(items, current.WorkerID)
	if err != nil || paused || len(items) != 1 || items[0].Sequence != later {
		t.Fatal("renewed subscription did not retain later work", err)
	}
	pending = delivery.buildPendingEvent(ctx, current, items, head, full)
	if ok, err := store.StageConnectorEventPending(ctx, current.Key(), pending); err != nil || !ok {
		t.Fatal("could not stage later attention on renewal", err)
	}
	delivery.client.Transport = verifierTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		r.Body.Close()
		return &http.Response{StatusCode: http.StatusGone, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	secondCtx, cancelSecond := context.WithTimeout(ctx, time.Second)
	defer cancelSecond()
	if delivery.deliverPending(secondCtx, current, pending) || calls != 2 {
		t.Fatalf("unchanged revision was not disposed after one terminal attempt: calls=%d", calls)
	}
	if _, found, err := store.ConnectorEventSubscription(ctx, current.Key()); err != nil || found {
		t.Fatal("unchanged revision remained after terminal callback result", err)
	}
}

func TestEventAttentionGuidanceDistinguishesNativeNotices(t *testing.T) {
	for _, copy := range []string{attentionEventDefinition["description"].(string), attentionReadGuidance("project", "worker")} {
		if !strings.Contains(copy, "ordinary messages with inbox_list") || !strings.Contains(copy, "inbox_list with attention=true for Controller subjects when recorded") || !strings.Contains(copy, "conversation ID returned by inbox_list with attention=true to inbox_thread") || !strings.Contains(copy, "Remote MCP snapshot and replay do not include the unabridged native notice view") || !strings.Contains(copy, "jobs_assigned") {
			t.Fatal("event copy should preserve ordinary tools and identify the native notice view")
		}
	}
}

func TestEventListReportsCompletionOnlyForModernProtocol(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			response := httptest.NewRecorder()
			var dispatcher eventDispatcher
			dispatcher.serveEvents(response, context.Background(), "events/list", []byte(`{"id":1}`), "", "", version)
			var payload struct {
				Result map[string]json.RawMessage
			}
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if response.Code != http.StatusOK || len(payload.Result["events"]) == 0 {
				t.Fatalf("successful event catalog missing: %d", response.Code)
			}
			got := string(payload.Result["resultType"])
			if (version == "2026-07-28" && got != `"complete"`) || (version != "2026-07-28" && got != "") {
				t.Fatalf("resultType=%q for %s", got, version)
			}
		})
	}
}

func TestAttentionArgumentsAcceptOrdinarySelectors(t *testing.T) {
	for _, tc := range []struct {
		input, worker string
	}{
		{`{"project":"my-project"}`, ""},
		{`{"worker_id":"worker_1","project":"my-project"}`, "worker_1"},
	} {
		args, ok := decodeAttentionArguments(json.RawMessage(tc.input))
		if !ok || args.Project != "my-project" || args.WorkerID != tc.worker {
			t.Fatalf("ordinary event arguments: got %+v, accepted %v", args, ok)
		}
	}
}

func TestValidatedCallbackAddressesShareOneDialBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	addresses := []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8")}
	want := []string{"1.1.1.1:443", "8.8.8.8:443"}
	result := &struct{ net.Conn }{}
	calls := 0
	// No DNS or sockets: these are numeric stand-ins for an already resolved
	// address set and a normal first connection that is unavailable.
	conn, err := dialValidatedCallbackAddresses(ctx, "tcp", "443", addresses, false, func(gotCtx context.Context, network, address string) (net.Conn, error) {
		parentDeadline, _ := ctx.Deadline()
		dialDeadline, bounded := gotCtx.Deadline()
		if !bounded || network != "tcp" || calls >= len(want) || address != want[calls] {
			t.Fatal("dial changed the ordering or resolved address")
		}
		calls++
		if calls == 1 {
			if !dialDeadline.Before(parentDeadline) {
				t.Fatal("first address did not reserve time for fallback")
			}
			return nil, context.DeadlineExceeded
		}
		if !dialDeadline.Equal(parentDeadline) || gotCtx.Err() != nil {
			t.Fatal("fallback lost the remaining original budget")
		}
		return result, nil
	})
	if err != nil || conn != result || calls != 2 {
		t.Fatalf("ordinary address fallback: calls=%d err=%v", calls, err)
	}
}

type deadlineRecordingResponse struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *deadlineRecordingResponse) SetWriteDeadline(at time.Time) error {
	w.deadlines = append(w.deadlines, at)
	return nil
}

func TestRemoteResponseSetsShortDeadlineBeforeEachOutput(t *testing.T) {
	out := &deadlineRecordingResponse{ResponseRecorder: httptest.NewRecorder()}
	scoped := privateRemoteResponse{out, time.Now().Add(remoteLifetime)}
	started := time.Now()
	scoped.WriteHeader(http.StatusOK)
	if _, err := scoped.Write([]byte("ordinary response")); err != nil {
		t.Fatal(err)
	}
	if err := scoped.FlushError(); err != nil {
		t.Fatal(err)
	}
	if len(out.deadlines) != 3 || out.Body.String() != "ordinary response" || !out.Flushed {
		t.Fatal("ordinary response output or deadline missing")
	}
	for _, deadline := range out.deadlines {
		if deadline.Before(started.Add(remoteWriteBudget)) || deadline.After(time.Now().Add(remoteWriteBudget)) {
			t.Fatal("output deadline does not use its own short budget")
		}
	}
}

func TestEventWorkerWatchReacquiresAfterOrdinaryRelease(t *testing.T) {
	sub := core.ConnectorEventSubscription{PrincipalID: "principal", ProjectID: "project", WorkerID: "worker"}
	var current, fallback eventWorkerWatch
	available := true
	var watchCalls, releaseCalls int
	register := func(principal, project, worker string) (<-chan struct{}, func(), error) {
		if principal != sub.PrincipalID || project != sub.ProjectID || worker != sub.WorkerID {
			t.Fatalf("unexpected watcher scope: %q %q %q", principal, project, worker)
		}
		watchCalls++
		if !available {
			return nil, nil, errors.New("slot temporarily unavailable")
		}
		available = false
		return make(chan struct{}), func() {
			releaseCalls++
			available = true
		}, nil
	}
	current.acquire(sub, register)
	fallback.acquire(sub, register)
	if eventIdleDelay(fallback.hints) != eventUnwatchedRecheck {
		t.Fatal("temporarily unwatched subscription must keep polling")
	}
	current.close()
	fallback.acquire(sub, register) // The next fallback poll can claim the released slot.
	if eventIdleDelay(fallback.hints) != eventIdleRecheck {
		t.Fatal("subscription did not return to hint-driven idle checks")
	}
	fallback.acquire(sub, register)
	fallback.close()
	fallback.close()
	if watchCalls != 3 || releaseCalls != 2 {
		t.Fatalf("registrations=%d releases=%d", watchCalls, releaseCalls)
	}
}

func TestResponseWritesStayWithinRemoteLifetime(t *testing.T) {
	out := &deadlineRecordingResponse{ResponseRecorder: httptest.NewRecorder()}
	end := time.Now().Add(time.Second)
	scoped := privateRemoteResponse{out, end}
	if err := scoped.FlushError(); err != nil {
		t.Fatal(err)
	}
	if len(out.deadlines) != 1 || !out.deadlines[0].Equal(end) {
		t.Fatal("flush outlives request", out.deadlines)
	}
}
