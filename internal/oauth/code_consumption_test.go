package oauth

import (
	"sync"
	"testing"
	"time"
)

// Concurrent attempts share a single reservation. Once admitted, the code
// cannot be used again. Refusal before admission has separate retry rules.
func TestReserveCodeConcurrentPresentationConsumesExactlyOnce(t *testing.T) {
	now := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	s := New(nil, "https://fixture.invalid")
	s.now = func() time.Time { return now }

	const code = "synthetic-concurrent-presentation"
	pending := pendingCode{clientID: "fixture-client", expires: now.Add(codeTTL)}
	key := digest(code)
	s.codes[key] = pending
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
			got, ok := s.reserveCode(key)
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
	s.finishCode(key, false)
	if _, ok := s.reserveCode(key); ok {
		t.Fatal("consumed code was available again")
	}
	if len(s.codes) != 0 {
		t.Fatal("consumed code remained stored")
	}
}
