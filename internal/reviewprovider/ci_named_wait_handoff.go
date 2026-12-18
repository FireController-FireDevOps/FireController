package reviewprovider

import (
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
	if w == nil || w.exact != expected || w.observedAt.IsZero() {
		return cimodel.NamedWatchIdentity{}, false
	}
	age := time.Since(w.observedAt)
	if age < 0 || age >= namedWaitHandoffMaxAge || !w.used.CompareAndSwap(false, true) {
		return cimodel.NamedWatchIdentity{}, false
	}
	return w.exact, true
}
