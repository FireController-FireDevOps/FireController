//go:build unix

package reviewprocess

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestOwnedGroupCleanupObservationReceipt(t *testing.T) {
	unavailable := errors.New("observation unavailable")
	for _, tc := range []struct {
		name         string
		observations []error
		want         error
	}{
		{"already absent", []error{syscall.ESRCH}, os.ErrProcessDone},
		{"later absence", []error{nil, syscall.ESRCH}, os.ErrProcessDone},
		{"still present", []error{nil}, nil},
		{"observation unavailable", []error{unavailable}, unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(0, 0)
			i := 0
			absent, err := waitOwnedGroupAbsent(42, func(_ int, signal syscall.Signal) error {
				if signal != 0 {
					t.Fatal("observation must be read-only")
				}
				value := tc.observations[min(i, len(tc.observations)-1)]
				i++
				return value
			}, func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) })
			if got := ownedGroupCleanupReceipt(absent, err); got != tc.want {
				t.Fatalf("cleanup receipt=%v, want %v", got, tc.want)
			}
			if now.Sub(time.Unix(0, 0)) > ownedGroupExitGrace {
				t.Fatal("observation exceeded its budget")
			}
		})
	}
}
