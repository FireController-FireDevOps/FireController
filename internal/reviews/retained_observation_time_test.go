package reviews

import (
	"testing"
	"time"
)

func TestNativeRetainedObservationTimeKeepsExactTimestamp(t *testing.T) {
	revision := int64(1)
	observedAt := time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	req := ObservationRequest{ExpectedRevision: &revision, RepositoryID: 1, Source: nativeSource, ObservedAt: observedAt}
	if err := validateObservation(&req); err == nil {
		t.Fatal("a fresh observation must still respect the clock bound")
	}
	if err := validateObservationWithRetainedTime(&req, observedAt); err != nil {
		t.Fatal("the original stored timestamp should be reusable:", err)
	}
	if req.ObservedAt != observedAt {
		t.Fatal("native publication changed its retained timestamp")
	}
}
