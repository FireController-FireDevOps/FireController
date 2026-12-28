package client

import (
	"context"
	"testing"
	"time"
)

func TestClientBundleContextBudget(t *testing.T) {
	start := time.Now()
	ctx, cancel := clientBundleContext(t.Context())
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || deadline.Before(start.Add(15*time.Minute)) || deadline.After(time.Now().Add(15*time.Minute)) {
		t.Fatal("client bundle deadline differs from its 15 minute budget", deadline)
	}
	parent, parentCancel := context.WithTimeout(t.Context(), time.Second)
	defer parentCancel()
	bounded, release := clientBundleContext(parent)
	defer release()
	got, _ := bounded.Deadline()
	want, _ := parent.Deadline()
	if !got.Equal(want) {
		t.Fatal("bundle budget extended caller deadline", got, want)
	}
}
