package reviewprovider

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

// A proof is only a short-lived witness, not stored or transferable authority.
// Five seconds accommodates the local bounded write boundary without allowing
// an observation to survive a scheduled retry. On failure, observe again.
const namedWaitHandoffMaxAge = 5 * time.Second

// NamedWaitSuccess is an internal-code-only provider witness. There is no
// exported producer, serializer or configuration shortcut. The private
// collector verifies the exact server reader's account before and after both
// provider snapshots. Copies deliberately share one consumption state.
type NamedWaitSuccess struct {
	witness *namedWaitSuccessWitness
}

type namedWaitSuccessWitness struct {
	exact      cimodel.NamedWatchIdentity
	observedAt time.Time
	used       atomic.Bool
}

// ConsumeExact checks the retained full identity and consumes one fresh proof.
// The future settlement transaction must call this after acquiring its writer
// and rechecking the original watch's authority and expiry, not before queuing
// the write. A failed transaction must independently observe a fresh proof.
func (proof NamedWaitSuccess) ConsumeExact(expected cimodel.NamedWatchIdentity) (cimodel.NamedWatchIdentity, bool) {
	w := proof.witness
	if w == nil || w.exact != expected || !claimFreshNamedWait(&w.used, w.observedAt, time.Since) {
		return cimodel.NamedWatchIdentity{}, false
	}
	return w.exact, true
}

// Claim before sampling the age: a delayed consumer must not reuse an age
// sampled before acquiring the witness. An expired winner must observe again.
func claimFreshNamedWait(used *atomic.Bool, observedAt time.Time, elapsed func(time.Time) time.Duration) bool {
	if observedAt.IsZero() || !used.CompareAndSwap(false, true) {
		return false
	}
	return freshNamedWaitHandoff(observedAt, elapsed)
}

func freshNamedWaitHandoff(observedAt time.Time, elapsed func(time.Time) time.Duration) bool {
	if observedAt.IsZero() {
		return false
	}
	age := elapsed(observedAt)
	return age >= 0 && age < namedWaitHandoffMaxAge
}

func namedWaitHandoffErr(observedAt time.Time, elapsed func(time.Time) time.Duration) error {
	if freshNamedWaitHandoff(observedAt, elapsed) {
		return nil
	}
	return &Error{Code: "provider_unavailable", Status: http.StatusServiceUnavailable, Message: "The exact named CI witness is no longer current; observe again."}
}
