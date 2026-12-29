package mcpadapter_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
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
	var overflow atomic.Bool
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var control struct {
			Type, Challenge string
		}
		if json.Unmarshal(body, &control) == nil && control.Type == "verification" {
			_ = json.NewEncoder(w).Encode(map[string]string{"challenge": control.Challenge})
			return
		}
		select {
		case events <- receivedEvent{r.Header.Clone(), body}:
		default:
			overflow.Store(true)
		}
	}))
	t.Cleanup(func() {
		receiver.Close()
		if overflow.Load() {
			t.Error("event fixture received more deliveries than its bounded buffer")
		}
	})
	releaseBurst, restoreCallbacks := mcpadapter.UseTestEventCallbacks(receiver.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs)
	defer restoreCallbacks()

	f, service, _, _, _ := connectorFixture(t)
	restoreCallbacks()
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
	subscribed := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`"},"delivery":`+delivery+`,"cursor":null}`)
	result, ok := subscribed["result"].(map[string]any)
	if !ok || !strings.HasPrefix(result["id"].(string), "sub_") || result["refreshBefore"] == nil {
		t.Fatalf("subscribe failed: %v", subscribed)
	}
	again := rpc("events/subscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`","worker_id":"`+f.recipient+`"},"delivery":`+delivery+`}`)
	if again["result"].(map[string]any)["id"] != result["id"] {
		t.Fatal("subscription id is not deterministic")
	}

	first := apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-1", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"Private body one"}`, 201)
	second := apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-2", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"Private body two"}`, 201)
	firstID, firstOK := first["id"].(string)
	secondID, secondOK := second["id"].(string)
	if !firstOK || !secondOK || firstID == "" || secondID == "" || firstID == secondID {
		t.Fatal("expected two distinct message receipt IDs")
	}
	releaseBurst()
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
	if event.Data.Messages != 2 || !slices.Equal(event.Data.MessageIDs, []string{firstID, secondID}) || strings.Contains(string(got.body), "Private body") {
		t.Fatalf("burst not coalesced into one bodiless event: %s", got.body)
	}

	if out := rpc("events/unsubscribe", `{"name":"worker.attention","arguments":{"project":"`+f.project+`"},"delivery":{"mode":"webhook","url":"`+receiver.URL+`/cb"}}`); out["result"] == nil {
		t.Fatalf("unsubscribe failed: %v", out)
	}
	apiRequest(t, f.handler, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, "event-message-3", f.sender, `{"recipient_worker_id":"`+f.recipient+`","body":"After unsubscribe"}`, 201)
	select {
	case extra := <-events:
		t.Fatalf("delivered after unsubscribe: %s", extra.body)
	case <-time.After(time.Second):
	}
}

// The callback can finish after the HTTP server's ordinary write deadline.
// The caller must still receive the subscription it just created.
func TestRemoteConnectorSlowEventVerification(t *testing.T) {
	const connectorWriteTimeout = 500 * time.Millisecond
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(connectorWriteTimeout + 100*time.Millisecond)
		_, _ = io.Copy(w, r.Body) // Echo the verification challenge.
	}))
	t.Cleanup(receiver.Close)
	release, restore := mcpadapter.UseTestEventCallbacks(receiver.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs)
	defer restore()
	f, service, _, _, _ := connectorFixtureWithWriteTimeout(t, connectorWriteTimeout)
	restore()
	release()
	if err := f.store.EnsureConnectorEventsSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	bearer := core.NewID("synthetic")
	connectorGrant(t, f, bearer, f.recipient, "slow-events", []string{"read"}, http.StatusOK)
	secret := "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 32))
	body := `{"jsonrpc":"2.0","id":7,"method":"events/subscribe","params":{
		"name":"worker.attention","arguments":{"project":"` + f.project + `"},
		"delivery":{"mode":"webhook","url":"` + receiver.URL + `/cb","secret":"` + secret + `"}}}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, service.URL+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Host = "connector.example.test"
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := service.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var reply struct {
		ID     int
		Result struct{ ID string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&reply); err != nil || resp.StatusCode != http.StatusOK || reply.ID != 7 || !strings.HasPrefix(reply.Result.ID, "sub_") {
		t.Fatalf("delayed subscription response: status %d, reply %+v, error %v", resp.StatusCode, reply, err)
	}
}
