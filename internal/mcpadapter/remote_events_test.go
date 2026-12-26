package mcpadapter_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/mcpadapter"
)

type receivedEvent struct {
	headers http.Header
	body    []byte
}

// TestRemoteConnectorEvents covers the MCP Events contract end to end: the
// advertised capability, verification, a signed coalesced delivery for a new
// message and unsubscribe.
func TestRemoteConnectorEvents(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	events := make(chan receivedEvent, 8)
	var refuse, misanswer atomic.Bool
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var control struct {
			Type, Challenge string
		}
		if json.Unmarshal(body, &control) == nil && control.Type == "verification" {
			if misanswer.Load() {
				control.Challenge = "not-" + control.Challenge
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": control.Challenge})
			return
		}
		if refuse.Load() {
			w.WriteHeader(http.StatusRequestEntityTooLarge) // Final at once; other failures retry first.
			return
		}
		events <- receivedEvent{r.Header.Clone(), body}
	}))
	t.Cleanup(receiver.Close)
	mcpadapter.UseTestEventCallbacks(receiver.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs)

	f, service, _, _, _ := connectorFixture(t)
	if err := f.store.EnsureConnectorEventsSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	bearer := core.NewID("synthetic")
	connectorGrant(t, f, bearer, f.recipient, "grant-events", []string{"read"}, 200)
	rpc := func(method, params string) map[string]any {
		t.Helper()
		body := `{"jsonrpc":"2.0","id":7,"method":"` + method + `","params":` + params + `}`
		r, err := http.NewRequestWithContext(t.Context(), "POST", service.URL+"/mcp", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "connector.example.test"
		r.Header.Set("Authorization", "Bearer "+bearer)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := service.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s status %d: %s", method, resp.StatusCode, out)
		}
		text := string(out)
		if i := strings.Index(text, "data: "); i >= 0 {
			text = strings.SplitN(text[i+6:], "\n", 2)[0]
		}
		var result map[string]any
		if err := json.Unmarshal([]byte(text), &result); err != nil {
			t.Fatalf("%s: %v: %s", method, err, out)
		}
		return result
	}

	initialized := rpc("initialize", `{"clientInfo":{"name":"fixture","version":"1"},"protocolVersion":"2025-03-26","capabilities":{}}`)
	capabilities := initialized["result"].(map[string]any)["capabilities"].(map[string]any)
	if _, ok := capabilities["events"]; !ok || capabilities["tools"] == nil {
		t.Fatalf("events capability not advertised: %v", capabilities)
	}
	listed := rpc("events/list", `{}`)["result"].(map[string]any)["events"].([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["name"] != "worker.attention" {
		t.Fatalf("unexpected events: %v", listed)
	}
	delivery := `{"mode":"webhook","url":"` + receiver.URL + `/cb","secret":"` + secret + `"}`
	if failed := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`","worker_id":"`+f.sender+`"},"delivery":`+delivery+`}`); failed["error"] == nil {
		t.Fatal("subscribed to a worker the connector does not hold")
	}
	if failed := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`"},"delivery":{"mode":"webhook","url":"`+receiver.URL+`/cb","secret":"whsec_c2hvcnQ="}}`); failed["error"] == nil {
		t.Fatal("accepted a short secret")
	}
	misanswer.Store(true)
	failed := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`"},"delivery":`+delivery+`}`)
	if refusal, ok := failed["error"].(map[string]any); !ok || refusal["code"] != float64(-32015) {
		t.Fatalf("a callback that failed its challenge was accepted: %v", failed)
	}
	if stored, err := f.store.ConnectorEventSubscriptions(t.Context()); err != nil || len(stored) != 0 {
		t.Fatal("an unproven callback was subscribed", stored, err)
	}
	misanswer.Store(false)
	subscribed := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`"},"delivery":`+delivery+`,"cursor":null}`)
	result, ok := subscribed["result"].(map[string]any)
	if !ok || !strings.HasPrefix(result["id"].(string), "sub_") || result["refreshBefore"] == nil {
		t.Fatalf("subscribe failed: %v", subscribed)
	}
	again := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`","worker_id":"`+f.recipient+`"},"delivery":`+delivery+`}`)
	if again["result"].(map[string]any)["id"] != result["id"] {
		t.Fatal("subscription id is not deterministic")
	}

	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return inbox.PublishBranchNotice(ctx, tx, core.Scope{ProjectID: f.project, PrincipalID: "service-test"},
			"quiet-coordinator", f.recipient, "Private body from quiet coordinator feed", inbox.NoticeQueuedMerge, "develop", 12, "", true)
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case quiet := <-events:
		t.Fatalf("quiet branch notice dispatched a webhook: %s", quiet.body)
	case <-time.After(250 * time.Millisecond):
	}

	apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-1", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"Private body one","kind":"question"}`, 201)
	apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-2", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"Private body two"}`, 201)
	apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-self", f.recipient, `{"recipient_worker_id":"`+f.recipient+`","body":"Private body to self"}`, 201)
	var got receivedEvent
	select {
	case got = <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("no event delivered")
	}
	id, stamp := got.headers.Get("webhook-id"), got.headers.Get("webhook-timestamp")
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + stamp + "."))
	mac.Write(got.body)
	if got.headers.Get("webhook-signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) || got.headers.Get("X-MCP-Subscription-Id") != result["id"] {
		t.Fatal("event is not signed for its subscription")
	}
	var event struct {
		EventID string `json:"eventId"`
		Name    string `json:"name"`
		Data    struct {
			WorkerID   string   `json:"worker_id"`
			Messages   int      `json:"messages"`
			MessageIDs []string `json:"message_ids"`
		} `json:"data"`
	}
	if err := json.Unmarshal(got.body, &event); err != nil || event.EventID != id || event.Name != "worker.attention" || event.Data.WorkerID != f.recipient {
		t.Fatalf("unexpected event %s", got.body)
	}
	if event.Data.Messages != 2 || len(event.Data.MessageIDs) != 2 || strings.Contains(string(got.body), "Private body") {
		t.Fatalf("burst not coalesced into one bodiless event: %s", got.body)
	}

	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET created_at=? WHERE project_id=? AND recipient_worker_id=?`, old, f.project, f.recipient)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case reminder := <-events:
		event.Data.Messages = -1
		if err := json.Unmarshal(reminder.body, &event); err != nil || event.Data.Messages != 0 || len(event.Data.MessageIDs) != 0 ||
			!strings.Contains(event.EventID, "_inbox_") || !strings.Contains(string(reminder.body), "2 pending, 2 over 1h, 1 open question, oldest 2h") ||
			!strings.Contains(string(reminder.body), "Answer open questions or close them as obsolete with a reason.") ||
			strings.Contains(string(reminder.body), "Private body") {
			t.Fatalf("expected one bodiless reminder without replaying events: %s", reminder.body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no inbox reminder delivered")
	}

	// A chat that cannot be woken opens the operators' wake_failed alert; the
	// next wake that works, or ending the subscription, clears it.
	wake := func(key string, refused bool, open int) {
		t.Helper()
		refuse.Store(refused)
		apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, key, f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"Wake"}`, 201)
		wakeFailures(t, f.store, f.project+"/"+f.recipient, open)
	}
	wake("event-refused", true, 1)
	wake("event-accepted", false, 0)
	select {
	case <-events:
	case <-time.After(10 * time.Second):
		t.Fatal("no event after the failed wake")
	}
	wake("event-refused-again", true, 1)

	// A second grant makes the original implicit selection ambiguous.
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO connector_credentials SELECT credential_id,project_id,? FROM connector_event_subscriptions WHERE id=?`, f.sender, result["id"])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out := rpc("events/unsubscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`"},"delivery":{"mode":"webhook","url":"`+receiver.URL+`/cb"}}`); out["error"] == nil {
		t.Fatalf("ambiguous unsubscribe reported success: %v", out)
	}
	if out := rpc("events/unsubscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`","worker_id":"`+f.recipient+`"},"delivery":{"mode":"webhook","url":"`+receiver.URL+`/cb"}}`); out["result"] == nil {
		t.Fatalf("unsubscribe failed: %v", out)
	}
	wakeFailures(t, f.store, f.project+"/"+f.recipient, 0)
	refuse.Store(false)
	apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-3", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"After unsubscribe"}`, 201)
	select {
	case extra := <-events:
		t.Fatalf("delivered after unsubscribe: %s", extra.body)
	case <-time.After(time.Second):
	}
}

// wakeFailures waits for the number of open wake_failed issues for a worker.
func wakeFailures(t *testing.T, store *core.Store, subject string, want int) {
	t.Helper()
	got := -1
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if err := store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='wake_failed' AND subject=? AND state='open'`, subject).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
	}
	t.Fatalf("open wake failures = %d, want %d", got, want)
}

func TestEventRetryRechecksDelivery(t *testing.T) {
	for _, change := range []string{"unchanged", "pause", "revocation", "expiry", "reload failure", "gone", "renewed before gone"} {
		t.Run(change, func(t *testing.T) {
			f := mutationFixture(t)
			ctx := t.Context()
			if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
				t.Fatal(err)
			}
			token := core.NewID("synthetic")
			connectorGrant(t, f, token, f.recipient, "grant", []string{"read"}, 200)
			target, err := f.store.ConnectorEventTarget(ctx, token, f.project, f.recipient)
			if err != nil {
				t.Fatal(err)
			}
			sub, err := f.store.SaveConnectorEventSubscription(ctx, core.ConnectorEventSubscription{
				ID: "sub_retry", CredentialID: target.CredentialID, ProjectID: f.project, WorkerID: f.recipient,
				Name: "worker.attention", Arguments: "{}", CallbackURL: "https://fixture.invalid/callback",
				ExpiresAt: time.Now().Add(time.Hour),
			})
			if err != nil {
				t.Fatal(err)
			}
			var first string
			calls := 0
			delivered := mcpadapter.DeliverEventForTest(ctx, f.store, sub, func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				id := r.Header.Get("webhook-id")
				if calls > 1 {
					if id == "" || id != first {
						t.Fatal("retry lost the event identity")
					}
					return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
				}
				first = id
				switch change {
				case "gone", "renewed before gone":
					if change == "renewed before gone" {
						renewed := sub
						renewed.ExpiresAt = sub.ExpiresAt.Add(time.Hour)
						if _, err := f.store.SaveConnectorEventSubscription(ctx, renewed); err != nil {
							t.Fatal(err)
						}
					}
					return &http.Response{StatusCode: http.StatusGone, Body: http.NoBody}, nil
				case "pause":
					_, err = f.store.DB().Exec(`INSERT INTO worker_pause_state VALUES(?,?,1,1,'waiting')`, f.project, f.recipient)
				case "revocation":
					_, err = f.store.DB().Exec(`UPDATE credentials SET revoked=1 WHERE id=?`, target.CredentialID)
				case "expiry":
					_, err = f.store.DB().Exec(`UPDATE connector_event_subscriptions SET expires_at='2000-01-01T00:00:00Z'`)
				case "reload failure":
					_, err = f.store.DB().Exec(`DROP TABLE connector_event_subscriptions`)
				}
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
			})
			if change == "gone" || change == "renewed before gone" {
				_, found, err := f.store.ConnectorEventSubscriptionByID(ctx, sub.ID)
				if err != nil || found != (change == "renewed before gone") {
					t.Fatalf("subscription after 410: found=%t err=%v", found, err)
				}
			}
			want := change == "unchanged"
			if delivered != want || want && calls != 2 || !want && calls != 1 {
				t.Fatalf("delivered %t after %d calls", delivered, calls)
			}
		})
	}
}
