package oauth

import (
	"sync"
	"testing"
	"time"
)

// The current policy consumes on first presentation, not on grant issuance.
// Exercise overlapping presentations without credentials, a database or a provider.
func TestTakeCodeConcurrentPresentationConsumesExactlyOnce(t *testing.T) {
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	s := New(nil, "https://fixture.invalid")
	s.now = func() time.Time { return now }

	const code = "synthetic-concurrent-presentation"
	pending := pendingCode{clientID: "fixture-client", expires: now.Add(codeTTL)}
	if !s.storeCode(digest(code), pending) {
		t.Fatal("could not store synthetic code")
	}
	const presentations = 16
	type result struct {
		code pendingCode
		ok   bool
	}
	results := make(chan result, presentations)
	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(presentations)
	for range presentations {
		go func() {
			ready.Done()
			<-start
			got, ok := s.takeCode(code)
			results <- result{code: got, ok: ok}
		}()
	}
	ready.Wait()
	close(start)
	winners := 0
	for range presentations {
		got := <-results
		if got.ok {
			winners++
			if got.code.clientID != pending.clientID || !got.code.expires.Equal(pending.expires) {
				t.Fatal("winner did not receive the original pending code")
			}
		}
	}
	if winners != 1 {
		t.Fatalf("got %d successful presentations, want exactly one", winners)
	}
	if _, ok := s.takeCode(code); ok {
		t.Fatal("consumed code was available again")
	}
	if len(s.codes) != 0 {
		t.Fatal("consumed code remained stored")
	}
}
