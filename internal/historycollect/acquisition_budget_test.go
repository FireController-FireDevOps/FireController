package historycollect

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestCaptureAcquisitionBudgetSeparatesWorkerLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active := t.Context()
		read, cancel := context.WithTimeout(active, 15*time.Second)
		defer cancel()
		time.Sleep(14 * time.Second)
		if err := captureAcquisitionError(read, nil); err != nil {
			t.Fatalf("in-budget capture: %v", err)
		}
		time.Sleep(time.Second)
		if err := captureAcquisitionError(read, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("capture at deadline: %v", err)
		}
		if active.Err() != nil {
			t.Fatalf("acquisition deadline canceled worker lifetime: %v", active.Err())
		}
	})
}
