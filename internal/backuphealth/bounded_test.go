package backuphealth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestReadsShareOneStalledReadAndStartAgainAfterIt(t *testing.T) {
	release, starts := make(chan struct{}), make(chan int, 8)
	count := 0 // only one read runs at a time, which the race detector checks
	reads := NewReads(func(string) (int, error) {
		count++
		starts <- count
		if count == 1 {
			<-release
		}
		return count, nil
	})
	stalled := reads.Start("report")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := stalled.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled read returned %v", err)
	}
	if reads.Start("report") != stalled {
		t.Fatal("a second reader was started for a stalled path")
	}
	close(release)
	if value, err := stalled.Wait(t.Context()); value != 1 || err != nil {
		t.Fatal(value, err)
	}
	if value, err := stalled.Wait(ctx); value != 1 || err != nil {
		t.Fatal("a finished read lost its result to a used-up budget", value, err)
	}
	if value, err := reads.Start("report").Wait(t.Context()); value != 2 || err != nil {
		t.Fatal(value, err)
	}
	if len(starts) != 2 {
		t.Fatal("reads started", len(starts))
	}
}
