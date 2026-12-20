package reviewexec

import (
	"errors"
	"testing"
)

func TestAutomaticContinuationReadErrorLocalizesOnlyRetainedUnavailability(t *testing.T) {
	retained := waitUnavailable()
	got := automaticContinuationReadError(retained)
	if !automaticProjectRefused(got) || !isWaitUnavailable(got) || !errors.Is(got, retained) {
		t.Fatalf("typed retained refusal not localized: %v", got)
	}
	if automaticContinuationReadError(got) != got {
		t.Fatal("already-local refusal was wrapped again")
	}
	operational := errors.New("fixture database error")
	if kept := automaticContinuationReadError(operational); kept != operational || automaticProjectRefused(kept) {
		t.Fatalf("ordinary database error was reclassified: %v", kept)
	}
	if automaticContinuationReadError(nil) != nil {
		t.Fatal("a successful read was reclassified")
	}
}
