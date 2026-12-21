package reviewruntime

import (
	"log/slog"
	"sync"
	"testing"
	"time"
)

type blockedCLIDiagnosticSink struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (s *blockedCLIDiagnosticSink) Write(p []byte) (int, error) {
	s.once.Do(func() { close(s.started) })
	<-s.release
	return len(p), nil
}

func TestCLIProcessDiagnosticsDoNotWaitForBlockedSink(t *testing.T) {
	sink := &blockedCLIDiagnosticSink{started: make(chan struct{}), release: make(chan struct{})}
	logger := slog.New(slog.NewTextHandler(sink, nil))
	queue := make(chan cliProcessDiagnostic, 1)
	wait := make(chan struct{})
	go func() {
		drainCLIProcessDiagnostics(queue)
		close(wait)
	}()
	var offered chan struct{}
	t.Cleanup(func() {
		close(sink.release)
		if offered != nil {
			select {
			case <-offered:
			case <-time.After(time.Second):
				t.Error("diagnostic offer did not return during cleanup")
				return
			}
		}
		close(queue)
		select {
		case <-wait:
		case <-time.After(time.Second):
			t.Error("diagnostic consumer did not finish draining")
		}
	})
	offerCLIProcessDiagnostic(queue, cliProcessDiagnostic{logger: logger, message: "initial advisory"})
	select {
	case <-sink.started:
	case <-time.After(time.Second):
		t.Fatal("diagnostic did not reach the synthetic sink")
	}
	offerCLIProcessDiagnostic(queue, cliProcessDiagnostic{logger: logger, message: "queued advisory"})

	offered = make(chan struct{})
	go func() {
		offerCLIProcessDiagnostic(queue, cliProcessDiagnostic{logger: logger, message: "overflow advisory"})
		close(offered)
	}()
	select {
	case <-offered:
	case <-time.After(time.Second):
		t.Fatal("full logging queue waited for its blocked sink")
	}
	if got := len(queue); got != cap(queue) {
		t.Fatalf("unexpected queued diagnostics: %d", got)
	}
}
