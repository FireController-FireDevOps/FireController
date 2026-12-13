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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/jobs"
	"github.com/benhook1013/FireController/internal/server"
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
		deliveries <- body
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
}

func TestEventAttentionGuidanceDistinguishesNativeNotices(t *testing.T) {
	for _, copy := range []string{attentionEventDefinition["description"].(string), attentionReadGuidance("project", "worker")} {
		if !strings.Contains(copy, "ordinary messages with inbox_list") || !strings.Contains(copy, "Controller notices require the opt-in native inbox view") || !strings.Contains(copy, "jobs_assigned") {
			t.Fatal("event copy should preserve ordinary tools and identify the native notice view")
		}
	}
}
