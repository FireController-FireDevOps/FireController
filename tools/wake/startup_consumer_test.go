//go:build unix

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestConsumerOwnershipPrecedesTrial(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(base, 0700); err != nil {
		t.Fatal(err)
	}
	count := 0
	start := func(ctx context.Context, key string) error {
		if key != wakeHelperKey(filepath.Join(base, "fc-wake"), "host") {
			t.Fatal("unexpected consumer key")
		}
		count++
		if release, err := lockState(filepath.Join(base, "fc-wake", "consumer.lock")); !errors.Is(err, syscall.EWOULDBLOCK) {
			if release != nil {
				release()
			}
			t.Fatal("counted start before locking", err)
		}
		return nil
	}
	if err := verifyPrivateWakeDirectory(base); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "fc-wake")); !os.IsNotExist(err) {
		t.Fatal("verification created state", err)
	}
	release, err := startConsumer(t.Context(), base, "Host", start)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = startConsumer(t.Context(), base, "host", start); !errors.Is(err, syscall.EWOULDBLOCK) || count != 1 {
		t.Fatal("second consumer counted", count, err)
	}
	release()
	if _, err = startConsumer(t.Context(), base, "host", func(context.Context, string) error { return os.ErrInvalid }); !errors.Is(err, os.ErrInvalid) {
		t.Fatal(err)
	}
	release2, err := startConsumer(t.Context(), base, "host", start)
	if err != nil || count != 2 {
		t.Fatal("failed trial kept lock", count, err)
	}
	release2()
}
