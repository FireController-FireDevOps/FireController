package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"log/slog"
	"testing"
	"time"
)

func TestRetentionDiagnosticsCancelledAdmissionIsBounded(t *testing.T) {
	sink := queuedDiagnosticLog(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m := &Manager{}
	if err := m.retain(ctx); err == nil {
		t.Fatal("cancelled admission succeeded")
	}
	var got map[string]any
	if err := json.Unmarshal(sink.read(t), &got); err != nil {
		t.Fatal(err)
	}
	if got["phase"] != "admission" || got["failed"] != true || got["safety_floor_over_budget"] != false || got["deferred"] != false || got["cancelled"] != true || got["deadline_exceeded"] != false || got["bundles_deleted"] != float64(0) || got["keepers_set_aside"] != float64(0) {
		t.Fatal(got)
	}
	allowed := map[string]bool{"time": true, "level": true, "msg": true, "phase": true, "duration_ms": true, "keepers_verified": true, "candidates_verified": true, "bundles_deleted": true, "keepers_set_aside": true, "failed": true, "safety_floor_over_budget": true, "deferred": true, "deadline_exceeded": true, "cancelled": true}
	for key := range got {
		if !allowed[key] {
			t.Fatal("unbounded diagnostic key", key)
		}
	}
}

type diagnosticLog chan []byte

func (d diagnosticLog) Write(p []byte) (int, error) {
	select {
	case d <- append([]byte(nil), p...):
	default:
	}
	return len(p), nil
}

func queuedDiagnosticLog(t *testing.T) diagnosticLog {
	t.Helper()
	d := make(diagnosticLog, 8)
	installDiagnosticHandler(t, slog.NewJSONHandler(d, nil))
	// These capture tests run serially. A prior best-effort production
	// queue may still be full, so give this capture its own consumer and
	// wait for all accepted records before restoring the previous sink.
	previous := managedBackupDiagnostics
	emitter := make(backupDiagnosticEmitter, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for deliver := range emitter {
			deliver()
		}
	}()
	managedBackupDiagnostics = emitter
	t.Cleanup(func() {
		managedBackupDiagnostics = previous
		close(emitter)
		<-done
	})
	return d
}

func TestQueuedDiagnosticLogRestoresStandardLogger(t *testing.T) {
	var output bytes.Buffer
	writer, flags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	log.SetOutput(&output)
	log.SetFlags(log.Ldate | log.Lshortfile)
	old := slog.Default()

	t.Run("capture", func(t *testing.T) {
		queuedDiagnosticLog(t)
	})

	if slog.Default() != old || log.Writer() != &output || log.Flags() != log.Ldate|log.Lshortfile {
		t.Fatal("queued diagnostic capture did not restore default and standard loggers")
	}
}

func (d diagnosticLog) read(t *testing.T) []byte {
	t.Helper()
	select {
	case p := <-d:
		return p
	case <-time.After(time.Second):
		t.Fatal("advisory diagnostic did not reach available sink")
		return nil
	}
}
