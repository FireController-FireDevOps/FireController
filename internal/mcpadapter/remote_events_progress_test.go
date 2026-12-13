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
		items[i] = core.ConnectorAttention{Sequence: int64(i + 1), Kind: "message", Sender: "worker"}
	}
	if pending, more := pendingEventPage(items, "worker"); len(pending) != 0 || !more {
		t.Fatalf("full suppressed page: pending=%d more=%v", len(pending), more)
	}
	items = append(items, core.ConnectorAttention{Sequence: eventPageLimit + 1, Kind: "message", Sender: "peer"})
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

func TestEventReadyJobKeepsAttentionWhenRecipientCompletedPrerequisite(t *testing.T) {
	items := []core.ConnectorAttention{
		{Sequence: 1, Kind: "message", Sender: "worker"},
		{Sequence: 2, Kind: "job_ready", Sender: "worker"},
		{Sequence: 3, Kind: "message", Sender: "peer"},
	}
	pending, _ := pendingEventPage(items, "worker")
	if len(pending) != 2 || pending[0].Sequence != 2 || pending[1].Sequence != 3 {
		t.Fatalf("ordinary ready job or incoming message lost: %v", pending)
	}
}

func TestEventsProtocolAcceptsMatchingModernAndOrdinaryLegacy(t *testing.T) {
	if !matchingEventProtocolVersion("2026-07-28", []byte(`{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28"}}`)) {
		t.Fatal("ordinary matching modern event version refused")
	}
	if !matchingEventProtocolVersion("2025-11-25", []byte(`{}`)) || !matchingEventProtocolVersion("", nil) {
		t.Fatal("ordinary legacy events were changed")
	}
}

func TestEventBurstObservesOnlyNewEligibleSequence(t *testing.T) {
	now := time.Unix(1, 0)
	var clock eventBurstClock
	clock.observe(now, 42)
	clock.observe(now.Add(18*time.Second), 42) // Ordinary hint with no new eligible row.
	if !clock.due(20*time.Second, 60*time.Second).Equal(now.Add(20 * time.Second)) {
		t.Fatal("unchanged attention must not extend quiet time")
	}
	clock.observe(now.Add(19*time.Second), 43) // Newly visible on timer or hint.
	if !clock.due(20*time.Second, 60*time.Second).Equal(now.Add(39 * time.Second)) {
		t.Fatal("new eligible attention must receive a full quiet period")
	}
	clock.observe(now.Add(55*time.Second), 44)
	if !clock.due(20*time.Second, 60*time.Second).Equal(now.Add(60 * time.Second)) {
		t.Fatal("a busy burst must retain its first observation cap")
	}
}
