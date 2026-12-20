package reviewexec

import "testing"

func TestHostedContinuationDueMatchesJournaledRelease(t *testing.T) {
	const released = "2026-01-02T03:04:05.123456789Z"
	const due = "2026-01-02T03:06:05.123456789Z"
	if !continuationDueMatchesRelease(released, due) {
		t.Fatal("exact delayed continuation was rejected")
	}
	for _, other := range []string{
		"2026-01-02T03:06:05.123456788Z",
		"2026-01-02T03:06:05.123456790Z",
	} {
		if continuationDueMatchesRelease(released, other) {
			t.Errorf("non-exact continuation deadline was accepted: %q", other)
		}
	}
	if continuationDueMatchesRelease("", due) {
		t.Fatal("missing release timestamp was accepted")
	}
}
