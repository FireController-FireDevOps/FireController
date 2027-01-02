//go:build unix

package reviewworkspace

import (
	"errors"
	"syscall"
	"testing"
	"time"
)

func TestFetchGroupAbsenceReceiptIsConservative(t *testing.T) {
	unknown := errors.New("unknown observation")
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"explicit absence", syscall.ESRCH, true},
		{"unknown observation", unknown, false},
		{"still present through deadline", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(0, 0)
			probe := func(_ int, signal syscall.Signal) error {
				if signal != 0 {
					t.Fatal("confirmation must only observe")
				}
				return tc.err
			}
			absent, err := waitFetchGroupAbsent(1, probe, func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) })
			if absent != tc.want || tc.err == unknown && !errors.Is(err, unknown) {
				t.Fatalf("unexpected receipt: absent=%v err=%v", absent, err)
			}
		})
	}
}
