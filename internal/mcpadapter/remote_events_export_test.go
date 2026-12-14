package mcpadapter

import (
	"crypto/x509"
	"sync"
	"sync/atomic"
	"time"
)

// UseTestEventCallbacks configures only the dispatcher constructed before
// restore. Call it from a nonparallel test. The dispatcher snapshots the
// transport and timing policy; release starts its clock after all burst writes.
func UseTestEventCallbacks(roots *x509.CertPool) (release func(), restore func()) {
	previousPrivate, previousRoots := allowPrivateEventCallbacks, eventCallbackRoots
	previousSettle, previousCap, previousInterval, previousNow := eventSettle, eventSettleCap, eventMinInterval, eventNow
	allowPrivateEventCallbacks, eventCallbackRoots = true, roots
	eventSettle, eventSettleCap, eventMinInterval = 350*time.Millisecond, time.Second, 0
	frozen := time.Now()
	var released atomic.Pointer[time.Time]
	eventNow = func() time.Time {
		if at := released.Load(); at != nil {
			return frozen.Add(time.Since(*at))
		}
		return frozen
	}
	return sync.OnceFunc(func() { at := time.Now(); released.Store(&at) }), sync.OnceFunc(func() {
		allowPrivateEventCallbacks, eventCallbackRoots = previousPrivate, previousRoots
		eventSettle, eventSettleCap, eventMinInterval, eventNow = previousSettle, previousCap, previousInterval, previousNow
	})
}
