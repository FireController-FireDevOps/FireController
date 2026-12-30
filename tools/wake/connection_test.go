package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func TestHelperTrialNeedsContinuousLiveProof(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fc-wake")
	if err := os.WriteFile(path, []byte("same file"), 0700); err != nil {
		t.Fatal(err)
	}
	installed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream, stop := context.WithCancel(ctx)
		confirmed := make(chan struct{}, 1)
		u := &selfUpdate{managed: true, executable: path, started: installed, trialID: "trial", look: time.Second, settle: selfUpdateSettle, confirm: func(context.Context, string, string) error { confirmed <- struct{}{}; return nil }}
		var proof wakeConnection
		u.listeners.active = map[*wakeConnection]struct{}{&proof: {}}
		proof.observe(stream, time.Now())
		done := make(chan struct{})
		go func() { defer close(done); u.run(ctx) }()
		// An initially connected process loses its stream and never reconnects.
		time.Sleep(10 * time.Second)
		stop()
		proof.disconnected(false)
		time.Sleep(3 * time.Minute)
		select {
		case <-confirmed:
			t.Fatal("disconnected helper earned trial confirmation")
		default:
		}
		// A healthy new stream must build its own full settlement interval.
		stream2, stop2 := context.WithCancel(ctx)
		defer stop2()
		for i := 0; i < 8; i++ {
			proof.observe(stream2, time.Now())
			time.Sleep(15 * time.Second)
		}
		proof.observe(stream2, time.Now())
		time.Sleep(2 * time.Second)
		select {
		case <-confirmed:
		default:
			t.Fatal("continuous authenticated proof did not confirm")
		}
		cancel()
		<-done
	})
}

func TestWakeConnectionPlannedRotationAndStaleProof(t *testing.T) {
	base := time.Now()
	stream, stop := context.WithCancel(t.Context())
	defer stop()
	var c wakeConnection
	c.observe(stream, base)
	for i := 1; i <= 7; i++ {
		c.observe(stream, base.Add(time.Duration(i)*15*time.Second))
	}
	stop()
	c.disconnected(true)
	if _, _, ok := c.settlement(base.Add(2*time.Minute), selfUpdateSettle); ok {
		t.Fatal("settled during rotation gap")
	}
	next, stopNext := context.WithCancel(t.Context())
	defer stopNext()
	c.observe(next, base.Add(2*time.Minute))
	live, cancel, ok := c.settlement(base.Add(2*time.Minute), selfUpdateSettle)
	if !ok {
		t.Fatal("healthy bounded stream rotation reset continuous proof")
	}
	defer cancel()
	stopNext()
	if live.Err() == nil {
		t.Fatal("disconnect did not cancel pending confirmation")
	}
	c.disconnected(true)
	late, stopLate := context.WithCancel(t.Context())
	defer stopLate()
	c.observe(late, base.Add(3*time.Minute))
	if _, _, ok := c.settlement(base.Add(3*time.Minute), selfUpdateSettle); ok {
		t.Fatal("stale proof bridged an outage")
	}
	if _, _, ok := c.settlement(base.Add(4*time.Minute), 0); ok {
		t.Fatal("dead open transport retained fresh proof")
	}
}

func TestWakeTrialDoesNotCombineListeners(t *testing.T) {
	now := time.Now()
	var first, second wakeConnection
	listeners := wakeListeners{active: map[*wakeConnection]struct{}{&first: {}, &second: {}}}
	for i := 0; i < 8; i++ {
		proof := &first
		if i >= 4 {
			proof = &second
		}
		proof.observe(t.Context(), now.Add(time.Duration(i-8)*15*time.Second))
	}
	if _, cancel, ok := listeners.settlement(now, selfUpdateSettle); ok {
		cancel()
		t.Fatal("combined two short listeners")
	}
	first.disconnected(false)
	for i := 0; i < 8; i++ {
		second.observe(t.Context(), now.Add(time.Duration(i)*15*time.Second))
	}
	_, cancel, ok := listeners.settlement(now.Add(105*time.Second), selfUpdateSettle)
	if !ok {
		t.Fatal("an unrelated failure reset the healthy listener")
	}
	cancel()
}
