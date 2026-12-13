package oauth

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestApprovedCodeKeepsItsClientAndOriginalWindowDuringIssuance(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	s := New(store, "https://controller.example")
	now := time.Now()
	s.now = func() time.Time { return now }
	client, _, err := s.registerRetainingCodes(ctx, "Local fixture", "none", []string{"https://client.example/return"})
	if err != nil {
		t.Fatal(err)
	}
	const key = "inert fixture key"
	code := pendingCode{clientID: client.ID, redirectURI: "https://client.example/return"}
	if err := s.publishCode(ctx, key, code); err != nil {
		t.Fatal(err)
	}
	want := now.Add(codeTTL)
	first, ok := s.reserveCode(key)
	if !ok || !first.expires.Equal(want) || first.clientID != code.clientID || first.redirectURI != code.redirectURI {
		t.Fatal("first reservation did not retain the approval")
	}
	now = now.Add(time.Minute)
	// This unit state transition stands in for typed proof supplied by core.
	s.finishCode(key, true)
	restored, ok := s.reserveCode(key)
	if !ok || !restored.expires.Equal(want) || restored.clientID != code.clientID || restored.redirectURI != code.redirectURI {
		t.Fatal("restored reservation changed the approval or deadline")
	}
	now = want.Add(time.Second)
	if !slices.Equal(s.protectedClients(), []string{client.ID}) {
		t.Fatal("in-flight issuance lost its registration protection at expiry")
	}
	s.finishCode(key, false)
	if len(s.protectedClients()) != 0 {
		t.Fatal("a completed exchange still protected its client")
	}
}
