package core

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEventSigningRefreshUsesOneExactOverlapBoundary(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 31, time.UTC)
	initial := ConnectorEventSubscription{Secret: "first fixture key"}
	rotated := ConnectorEventSubscription{Secret: "second fixture key"}
	if err := applyConnectorEventSigningRefresh(&rotated, initial, t0); err != nil || rotated.PreviousSecret != initial.Secret || !rotated.RotatedAt.Equal(t0) {
		t.Fatalf("ordinary first rotation failed: %v", err)
	}
	// Retained fields are all the next process needs to tell whether the
	// same-key renewal preserves the original signing overlap deadline.
	retained := ConnectorEventSubscription{Secret: rotated.Secret, PreviousSecret: rotated.PreviousSecret, RotatedAt: rotated.RotatedAt}
	before := t0.Add(24*time.Hour - time.Nanosecond)
	renewed := ConnectorEventSubscription{Secret: retained.Secret}
	if err := applyConnectorEventSigningRefresh(&renewed, retained, before); err != nil || !renewed.RotatedAt.Equal(t0) || !renewed.ConnectorEventPreviousSigningKeyActive(before) {
		t.Fatalf("ordinary renewal moved the signing overlap: %v", err)
	}
	for _, replacement := range []string{initial.Secret, "third fixture key"} {
		var failure *Error
		if err := applyConnectorEventSigningRefresh(&ConnectorEventSubscription{Secret: replacement}, retained, before); !errors.As(err, &failure) ||
			failure.Status != 409 || !strings.Contains(failure.Message, t0.Add(24*time.Hour).Format(time.RFC3339Nano)) {
			t.Fatalf("overlapping rotate did not report its UTC retry boundary: %v", err)
		}
	}
	boundary := t0.Add(24 * time.Hour)
	next := ConnectorEventSubscription{Secret: "third fixture key"}
	if retained.ConnectorEventPreviousSigningKeyActive(boundary) {
		t.Fatal("old signing overlap persisted beyond the exact boundary")
	}
	if err := applyConnectorEventSigningRefresh(&next, retained, boundary); err != nil || next.PreviousSecret != retained.Secret || !next.RotatedAt.Equal(boundary) {
		t.Fatalf("ordinary boundary rotation failed: %v", err)
	}
}

func TestEventSigningEquivalentRetainedRenewalKeepsOverlap(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	key := "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 24))
	previous := "whsec_" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("p", 24)))
	retained := ConnectorEventSubscription{Secret: key + "\n", PreviousSecret: previous, RotatedAt: t0}
	renewal := ConnectorEventSubscription{Secret: key}
	if err := applyConnectorEventSigningRefresh(&renewal, retained, t0.Add(time.Hour)); err != nil ||
		renewal.Secret != retained.Secret || renewal.PreviousSecret != previous || !renewal.RotatedAt.Equal(t0) {
		t.Fatal("equivalent renewal changed retained signing state")
	}
}
