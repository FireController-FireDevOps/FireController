package mcpadapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestEventTTLClampsWithoutOverflow(t *testing.T) {
	for _, tc := range []struct {
		ms   int64
		want time.Duration
	}{
		{time.Minute.Milliseconds(), eventMinTTL},
		{(3 * time.Hour).Milliseconds(), 3 * time.Hour},
		{math.MaxInt64, eventMaxTTL},
	} {
		if got := eventTTL(tc.ms); got != tc.want {
			t.Fatalf("ttl = %v; want %v", got, tc.want)
		}
	}
}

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

func TestEventStartupResumesWhenStorageRecovers(t *testing.T) {
	attempts := 0
	var started []string
	resumeEventSubscriptions(t.Context(), 0, func(context.Context) ([]core.ConnectorEventSubscription, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("temporarily unavailable")
		}
		return []core.ConnectorEventSubscription{{ID: "existing"}}, nil
	}, func(key core.ConnectorEventKey) { started = append(started, key.ID) })
	if attempts != 2 || len(started) != 1 || started[0] != "existing" {
		t.Fatalf("attempts = %d; resumed = %v", attempts, started)
	}
}

func TestEventExpiryHonorsGrantBoundary(t *testing.T) {
	now := time.Unix(1000, 0)
	sub := core.ConnectorEventSubscription{ExpiresAt: now}
	if eventExpired(sub, now.Add(-time.Millisecond)) || !eventExpired(sub, now) {
		t.Fatal("expiry boundary is not exclusive")
	}
	sub.ExpiresAt = now.Add(time.Hour)
	if eventExpired(sub, now) {
		t.Fatal("a renewed subscription should remain eligible")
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
}
