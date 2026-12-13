package mcpadapter

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
)

func TestEventProgressFullSuppressedPageHasContinuation(t *testing.T) {
	items := make([]core.ConnectorAttention, eventPageLimit)
	for i := range items {
		items[i] = core.ConnectorAttention{Sequence: int64(i + 1), Sender: "worker"}
	}
	if pending, more := pendingEventPage(items, "worker"); len(pending) != 0 || !more {
		t.Fatalf("full suppressed page: pending=%d more=%v", len(pending), more)
	}
	items = append(items, core.ConnectorAttention{Sequence: eventPageLimit + 1, Sender: "peer"})
	if pending, more := pendingEventPage(items[eventPageLimit:], "worker"); len(pending) != 1 || more || pending[0].Sequence != eventPageLimit+1 {
		t.Fatalf("next short page: pending=%v more=%v", pending, more)
	}
}

func TestEventProgressRetriesOnlyTheSameCursor(t *testing.T) {
	key := core.ConnectorEventKey{CredentialID: "fixture-owner", ID: "fixture-subscription", CreationID: "fixture-creation"}
	var attempts int
	committed := commitEventPosition(t.Context(), 0, key, 17, func(_ context.Context, got core.ConnectorEventKey, after int64) (bool, error) {
		attempts++
		if got != key || after != 17 {
			t.Fatalf("cursor operation changed: position=%d", after)
		}
		if attempts == 1 {
			return false, errors.New("temporary storage failure")
		}
		return true, nil
	})
	if !committed || attempts != 2 {
		t.Fatalf("committed=%v attempts=%d", committed, attempts)
	}
}

func TestEventProgressStopsOnMissingOrCanceledCreation(t *testing.T) {
	var attempts int
	if commitEventPosition(t.Context(), 0, core.ConnectorEventKey{}, 17, func(context.Context, core.ConnectorEventKey, int64) (bool, error) {
		attempts++
		return false, nil
	}) || attempts != 1 {
		t.Fatal("missing creation did not stop progress")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if commitEventPosition(ctx, time.Hour, core.ConnectorEventKey{}, 17, func(context.Context, core.ConnectorEventKey, int64) (bool, error) {
		attempts++
		cancel()
		return false, errors.New("temporary storage failure")
	}) || attempts != 2 {
		t.Fatal("cancellation did not stop progress")
	}
}

func TestEventIdleDelayKeepsUnwatchedDiscoveryWithinOrdinarySettleBudget(t *testing.T) {
	if got := eventIdleDelay(nil); got <= 0 || got+eventSettle > eventSettleCap {
		t.Fatalf("unwatched check %v plus quiet period should fit within %v", got, eventSettleCap)
	}
	if got := eventIdleDelay(make(chan struct{})); got != eventIdleRecheck {
		t.Fatalf("watched event polling changed: %v", got)
	}
}

type ordinaryEventResponseBody struct {
	*strings.Reader
	closed bool
}

func (b *ordinaryEventResponseBody) Close() error {
	b.closed = true
	return nil
}

func TestEventAcknowledgmentReadsBodyOnlyForVerification(t *testing.T) {
	body := &ordinaryEventResponseBody{Reader: strings.NewReader("ordinary accepted response")}
	if status, err := eventCallbackResponse(&http.Response{StatusCode: http.StatusAccepted, Body: body}, nil); status != http.StatusAccepted || err != nil || !body.closed || body.Len() != len("ordinary accepted response") {
		t.Fatalf("unexpected ordinary acknowledgment: status=%d error=%v closed=%v remaining=%d", status, err, body.closed, body.Len())
	}
	verification := &ordinaryEventResponseBody{Reader: strings.NewReader(`{"challenge":"ordinary"}`)}
	var response []byte
	if status, err := eventCallbackResponse(&http.Response{StatusCode: http.StatusOK, Body: verification}, &response); status != http.StatusOK || err != nil || !verification.closed || string(response) != `{"challenge":"ordinary"}` {
		t.Fatalf("verification did not use its response body: status=%d error=%v closed=%v", status, err, verification.closed)
	}
}
