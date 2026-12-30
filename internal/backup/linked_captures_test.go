package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManagedBackupLinksCapturesThePreviousOneHolds(t *testing.T) {
	f, m := newManagedFixture(t, 2)
	captures := filepath.Join(f.dir, "review-captures")
	if err := os.MkdirAll(captures, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	write := func(name string, at time.Time) string {
		relative := "review-captures/review_attempt_" + name + ".json"
		path := filepath.Join(f.dir, relative)
		if err := os.WriteFile(path, []byte(`{"capture":"`+name+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return relative
	}
	const count = 200
	for i := range count {
		write(hexName(i), old)
	}
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	first, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	added := write(hexName(count), time.Now())
	rewritten := write(hexName(0), time.Now())
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	second, err := ReadStatus(t.Context(), f.dir)
	if err != nil || second.LastSuccess.ID == first.LastSuccess.ID {
		t.Fatal(second, err)
	}
	linked, copied := 0, 0
	for i := range count {
		relative := "review-captures/review_attempt_" + hexName(i) + ".json"
		a, aErr := os.Lstat(filepath.Join(first.LastSuccess.Path, relative))
		b, bErr := os.Lstat(filepath.Join(second.LastSuccess.Path, relative))
		if aErr != nil || bErr != nil {
			t.Fatal(aErr, bErr)
		}
		if !os.SameFile(a, b) {
			copied++
		} else if linked++; relative == rewritten {
			t.Fatal("linked a capture written since the previous backup")
		}
	}
	// About one in captureRecopy is copied afresh.
	if linked < count*3/4 || copied < 2 {
		t.Fatal("linked", linked, "copied", copied)
	}
	if _, err = os.Lstat(filepath.Join(second.LastSuccess.Path, added)); err != nil {
		t.Fatal("new capture missing", err)
	}
	// Deleting the older bundle leaves the newer one whole.
	if err = os.RemoveAll(first.LastSuccess.Path); err != nil {
		t.Fatal(err)
	}
	if _, err = Inspect(t.Context(), second.LastSuccess.Path); err != nil {
		t.Fatal(err)
	}
}

func hexName(i int) string {
	const digits = "0123456789abcdef"
	name := []byte("00000000000000000000000000000000")
	name[29], name[30], name[31] = digits[i>>8&15], digits[i>>4&15], digits[i&15]
	return string(name)
}

func TestManagedStartupGraceCountsFromTheDueTime(t *testing.T) {
	const grace = 3 * time.Minute
	for _, test := range []struct{ sinceDue, wait time.Duration }{
		{-10 * time.Minute, 10 * time.Minute}, // not due yet: unchanged
		{-time.Minute, grace},                 // falls due during startup
		{0, grace},
		{2 * time.Minute, time.Minute}, // an earlier restart used part of it
		{time.Hour, 0},
	} {
		_, m := newManagedFixture(t, 1)
		now := time.Now()
		m.now = func() time.Time { return now }
		m.grace, m.next = grace, now.Add(-test.sinceDue)
		ctx, cancel := context.WithCancel(t.Context())
		m.wait = func(_ context.Context, d time.Duration) error {
			cancel()
			if max(d, 0) != test.wait {
				t.Errorf("due %v ago waited %v, want %v", test.sinceDue, d, test.wait)
			}
			return ctx.Err()
		}
		if err := m.Run(ctx, nil); err != nil {
			t.Fatal(err)
		}
	}
}
