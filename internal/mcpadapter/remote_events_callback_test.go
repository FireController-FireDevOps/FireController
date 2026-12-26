package mcpadapter

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestEventVerificationCacheEvictsExpiredAndOldEntries(t *testing.T) {
	now := time.Unix(1000, 0)
	d := &eventDispatcher{now: func() time.Time { return now }, verified: map[string]time.Time{}}
	for i := 0; i <= eventVerificationLimit; i++ {
		d.recordCallbackVerification(fmt.Sprint(i))
		now = now.Add(time.Second)
	}
	if len(d.verified) != eventVerificationLimit || d.callbackRecentlyVerified("0") || !d.callbackRecentlyVerified("1") {
		t.Fatal("cache did not retain its bounded set of fresh entries")
	}
	now = now.Add(eventVerificationTTL)
	d.recordCallbackVerification("fresh")
	if len(d.verified) != 1 || !d.callbackRecentlyVerified("fresh") {
		t.Fatal("expired entries were not dropped on insertion")
	}
}

type verifierTransport func(*http.Request) (*http.Response, error)

func (f verifierTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestEventVerificationObservesSignedChallengeThroughFakeClient(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	const callback = "https://not-used.example.test/fixture"
	const id = "sub_fixture"
	seen := 0
	asReceiver := verifierTransport(func(r *http.Request) (*http.Response, error) {
		seen++
		defer r.Body.Close()
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var challenge struct{ Type, Challenge string }
		if err := json.Unmarshal(body, &challenge); err != nil || challenge.Type != "verification" || challenge.Challenge == "" ||
			r.Method != http.MethodPost || r.URL.String() != callback || r.Header.Get("X-MCP-Subscription-Id") != id {
			t.Fatal("callback verifier did not send the expected challenge")
		}
		mac := hmac.New(sha256.New, key)
		io.WriteString(mac, r.Header.Get("webhook-id")+"."+r.Header.Get("webhook-timestamp")+".")
		mac.Write(body)
		if r.Header.Get("webhook-signature") != "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			t.Fatal("callback challenge was not signed for verification")
		}
		response, err := json.Marshal(map[string]string{"challenge": challenge.Challenge})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(response)))}, nil
	})
	d := &eventDispatcher{now: time.Now, verified: map[string]time.Time{}, client: &http.Client{Transport: asReceiver}}
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key)
	if err := d.verify(t.Context(), "fixture-credential", callback, secret, id); err != nil || seen != 1 {
		t.Fatalf("successful verification did not observe the signed challenge: seen=%d err=%v", seen, err)
	}
	// The base64 decoder ignores newline separators, so identical decoded
	// keys share the successful proof.
	equivalent := secret[:12] + "\n" + secret[12:]
	if err := d.verify(t.Context(), "fixture-credential", callback, equivalent, id); err != nil || seen != 1 {
		t.Fatalf("equivalent key did not reuse successful proof: seen=%d err=%v", seen, err)
	}
	key = []byte("fedcba9876543210fedcba9876543210")
	next := "whsec_" + base64.StdEncoding.EncodeToString(key)
	if err := d.verify(t.Context(), "fixture-credential", callback, next, id); err != nil || seen != 2 {
		t.Fatalf("second fixture key did not establish its own successful proof: seen=%d err=%v", seen, err)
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

func TestCallbackGoneDropDiagnosticReportsOnlyConfirmedCleanup(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		want  string
		level string
	}{
		{"confirmed", nil, "mcp_events_subscription_dropped", "INFO"},
		{"unconfirmed", errors.New("private storage diagnostic"), "mcp_events_subscription_drop_unconfirmed", "WARN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			logCallbackGoneDrop(slog.New(slog.NewJSONHandler(&out, nil)), "sub_inert", tc.err)
			var entry map[string]any
			if err := json.Unmarshal(out.Bytes(), &entry); err != nil {
				t.Fatal(err)
			}
			if entry["msg"] != tc.want || entry["level"] != tc.level || entry["reason"] != "gone" || entry["subscription"] != "sub_inert" {
				t.Fatalf("unexpected categorical diagnostic: %v", entry)
			}
			if strings.Contains(out.String(), "private storage diagnostic") {
				t.Fatal("diagnostic disclosed storage error")
			}
		})
	}
}

func TestCallbackFailureClassIsCategorical(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{nil, "http_status"},
		{fmt.Errorf("callback operation: %w", context.Canceled), "canceled"},
		{fmt.Errorf("callback operation: %w", context.DeadlineExceeded), "timeout"},
		{errors.New("ordinary connection unavailable"), "transport"},
	} {
		if got := callbackFailureClass(test.err); got != test.want {
			t.Fatalf("failure class = %q, want %q", got, test.want)
		}
	}
}

func TestAttentionDisplayDistinguishesReadinessUpdatesFromJobCount(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		messages, readinessUpdates int
		pageFull                   bool
		want                       string
	}{
		{"jobs-only full page", 0, eventPageLimit, true, "0 new messages and 100 job readiness updates. More activity may be pending."},
		{"messages-only full page", eventPageLimit, 0, true, "100 new messages and 0 job readiness updates. More activity may be pending."},
		{"single message and readiness event", 1, 1, false, "1 new message and 1 job readiness update."},
		{"inbox reminder without new activity", 0, 0, false, "0 new messages and 0 job readiness updates."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const inbox = "2 pending, 1 over 1h"
			want := "FireController: " + inbox + ". " + tc.want + " Read them with inbox_list and jobs_assigned (project demo, as_worker fixture)."
			if got := attentionDisplaySummary(inbox, "demo", "fixture", tc.messages, tc.readinessUpdates, tc.pageFull); got != want {
				t.Fatalf("summary = %q; want %q", got, want)
			}
		})
	}
}

func TestDeliveredPageRetriesOnlyThePositionWrite(t *testing.T) {
	for _, failures := range []int{0, 1, 3, 4} {
		calls, waits := 0, 0
		ok := recordDeliveredPage(t.Context(), func() error {
			calls++
			if calls <= failures {
				return errors.New("busy")
			}
			return nil
		}, func(context.Context, time.Duration) bool { waits++; return true })
		if ok != (failures < 4) || calls != min(failures+1, 4) || waits != min(failures, 3) {
			t.Fatalf("after %d failures: ok=%t writes=%d waits=%d", failures, ok, calls, waits)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if recordDeliveredPage(ctx, func() error { return ctx.Err() }, sleepCtx) {
		t.Fatal("cancelled write reported success")
	}
}
