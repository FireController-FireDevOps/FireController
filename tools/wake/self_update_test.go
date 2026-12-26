//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestHelperMovesOnlyWhenNothingIsInHand(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "wake", "fc-wake")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	started, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	moved := make(chan string, 4)
	u := &selfUpdate{installation: clientupdate.Installation{Root: root}, managed: true, executable: path, started: started, look: time.Millisecond, settle: time.Hour,
		execute: func(program string, _, _ []string) error { moved <- program; return os.ErrPermission }}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	activity.RLock() // a wake is being delivered
	go u.run(ctx)
	if err := os.WriteFile(path+".new", []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	select {
	case <-moved:
		t.Fatal("moved during a wake")
	case <-time.After(200 * time.Millisecond):
	}
	activity.RUnlock()
	select {
	case program := <-moved:
		if program != path {
			t.Fatal(program)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("never moved")
	}
	// The new file could not start: wakes go on, without trying it again.
	select {
	case <-moved:
		t.Fatal("tried the same file again")
	case <-time.After(200 * time.Millisecond):
	}
	if !activity.TryLock() {
		t.Fatal("wakes stayed held")
	}
	activity.Unlock()
}
