package oauth

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestRegistrationRetryAfterAtWindowBoundary(t *testing.T) {
	s := New(nil, "https://controller.example")
	now := time.Now()
	s.now = func() time.Time { return now }
	s.registrations = make([]time.Time, registrationRate)
	for i := range s.registrations {
		s.registrations[i] = now.Add(-time.Hour + time.Second)
	}
	now = now.Add(time.Millisecond)
	if got := s.registrationRetryAfter(); got != 1 || len(s.registrations) != registrationRate {
		t.Fatalf("retained window: retry = %d, attempts = %d", got, len(s.registrations))
	}
	now = now.Add(time.Second - time.Millisecond)
	if got := s.registrationRetryAfter(); got != 0 || len(s.registrations) != 1 {
		t.Fatalf("released window: retry = %d, attempts = %d", got, len(s.registrations))
	}
}

func TestOAuthClientLookupUnavailableClassifiesStorageOnly(t *testing.T) {
	for _, tc := range []struct {
		code string
		want bool
	}{
		{"overloaded", true},
		{"storage_unavailable", true},
		{"not_found", false},
		{"internal_error", false},
	} {
		if got := oauthClientLookupUnavailable(fmt.Errorf("lookup: %w", core.Fail(tc.code, "inert fixture", 500))); got != tc.want {
			t.Errorf("lookup %s: unavailable = %t", tc.code, got)
		}
	}
}

func TestOAuthHandlersDistinguishTemporaryClientLookupFailure(t *testing.T) {
	f := newFixture(t)
	client := f.register(`{"redirect_uris":["https://client.test/cb"],"token_endpoint_auth_method":"none","client_name":"Local fixture"}`)["client_id"].(string)
	const unknown = "unregistered-local-client"
	checkConsentWorkers := func(clientID string, status int, code string) {
		t.Helper()
		query := url.Values{"request": {authorizeQuery(clientID, nil)}}
		r := httptest.NewRequest(http.MethodGet, origin+"/api/v1/oauth/authorization/projects/managed/workers?"+query.Encode(), nil)
		r.AddCookie(f.cookie)
		w := f.do(r)
		result, _ := decode(t, w)["error"].(map[string]any)
		if w.Code != status || result["code"] != code {
			t.Fatalf("consent-worker lookup: %d, expected %d and %s", w.Code, status, code)
		}
	}
	checkConsentWorkers(unknown, http.StatusBadRequest, "invalid_authorization_request")
	response := f.token(url.Values{"client_id": {unknown}, "grant_type": {"authorization_code"}})
	if response.Code != http.StatusUnauthorized || decode(t, response)["error"] != "invalid_client" {
		t.Fatalf("unknown client response: %d", response.Code)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal("could not close the local client lookup store")
	}
	checkConsentWorkers(client, http.StatusServiceUnavailable, "temporarily_unavailable")
	response = f.token(url.Values{"client_id": {client}, "grant_type": {"authorization_code"}})
	if response.Code != http.StatusServiceUnavailable || decode(t, response)["error"] != "temporarily_unavailable" {
		t.Fatalf("unavailable client lookup response: %d", response.Code)
	}
}
