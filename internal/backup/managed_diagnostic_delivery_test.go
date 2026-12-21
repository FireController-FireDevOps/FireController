package backup

import (
	"testing"
	"time"
)

func TestManagedDiagnosticEmissionDoesNotQueueBehindBlockedSink(t *testing.T) {
	emitter := newBackupDiagnosticEmitter(1)
	defer close(emitter)
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	if !emitter.tryEmit(func() {
		close(started)
		<-release
	}) {
		t.Fatal("empty emitter rejected diagnostics")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("diagnostic did not reach the sink")
	}
	if !emitter.tryEmit(func() {}) {
		t.Fatal("available queue slot rejected diagnostics")
	}
	dropped := make(chan bool, 1)
	go func() { dropped <- !emitter.tryEmit(func() {}) }()
	select {
	case ok := <-dropped:
		if !ok {
			t.Fatal("full emitter queued another diagnostic")
		}
	case <-time.After(time.Second):
		t.Fatal("emission waited for an available slot")
	}
}
