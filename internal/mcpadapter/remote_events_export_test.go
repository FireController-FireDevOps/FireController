package mcpadapter

import (
	"context"
	"crypto/x509"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// UseTestEventCallbacks lets remote MCP events reach a loopback TLS receiver
// with short burst timing.
func UseTestEventCallbacks(roots *x509.CertPool) {
	allowPrivateEventCallbacks, eventCallbackRoots = true, roots
	eventIdleRecheck = 50 * time.Millisecond
	eventSettle, eventSettleCap, eventMinInterval = 100*time.Millisecond, 300*time.Millisecond, 0
}

// DeliverEventForTest exercises a retry without real sleeps or network calls.
func DeliverEventForTest(ctx context.Context, store *core.Store, sub core.ConnectorEventSubscription, send func(*http.Request) (*http.Response, error)) bool {
	d := newEventDispatcher(ctx, store, nil)
	d.client = &http.Client{Transport: verifierTransport(send)}
	return d.deliver(ctx, sub, attentionDeliveryPage{}, inbox.WakeSummary{}, []time.Duration{0})
}
