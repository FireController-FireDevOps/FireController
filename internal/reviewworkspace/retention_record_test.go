package reviewworkspace

import (
	"context"
	"errors"
	"os"
	"testing"
)

type ordinaryCheckoutRecordError struct{ error }

func (ordinaryCheckoutRecordError) CheckoutEligibilityRecordError() {}

func TestPruneScanRecordErrorReportsAndRetainsIndependentCursor(t *testing.T) {
	record := ordinaryCheckoutRecordError{errors.New("unreadable record")}
	scan := pruneScanSession{phase: 1, cursor: pruneScanCursor{
		pending: []os.DirEntry{pruneScanTestEntry("current"), pruneScanTestEntry("next")},
	}}
	if !scan.advanceRecordError(t.Context(), record) {
		t.Fatal("explicit record classification lost")
	}
	if err := scan.finishPassReport(t.Context(), nil, scan.eligibilityRecordErr); !errors.Is(err, record) {
		t.Fatal("record error was not reported", err)
	}
	entry, err := scan.cursor.peek(t.Context())
	if err != nil || entry == nil || entry.Name() != "next" {
		t.Fatal("independent scan position lost", entry, err)
	}
	if err := scan.finishPassReport(t.Context(), nil, scan.eligibilityRecordErr); !errors.Is(err, record) {
		t.Fatal("record error lost across bounded page", err)
	}
	failure := errors.New("unclassified failure")
	if scan.advanceRecordError(t.Context(), failure) {
		t.Fatal("unclassified failure treated as local")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if scan.advanceRecordError(ctx, record) {
		t.Fatal("stopped record advanced")
	}
	if err := scan.finishPassReport(t.Context(), failure, scan.eligibilityRecordErr); !errors.Is(err, failure) || !errors.Is(err, record) {
		t.Fatal("terminal failure or recorded problem lost", err)
	}
	if scan.phase != 0 || scan.eligibilityRecordErr != nil {
		t.Fatal("terminal failure did not reset scan")
	}
}
