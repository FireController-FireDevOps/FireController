package oauth

import (
	"fmt"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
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
