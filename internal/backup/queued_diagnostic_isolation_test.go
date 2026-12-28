package backup

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestQueuedDiagnosticCaptureIsolatesFullPriorEmitter(t *testing.T) {
	// Simulate an earlier diagnostic sink whose consumer is delayed. There
	// is no timing assumption: this queue is deliberately full.
	previous := managedBackupDiagnostics
	saturated := make(backupDiagnosticEmitter, 8)
	for range cap(saturated) {
		if !saturated.tryEmit(func() {}) {
			t.Fatal("could not fill prior emitter")
		}
	}
	managedBackupDiagnostics = saturated
	t.Cleanup(func() { managedBackupDiagnostics = previous })
	drained := make(chan struct{})
	t.Run("capture", func(t *testing.T) {
		sink := queuedDiagnosticLog(t)
		emitManagedBackupDiagnostic(context.Background(), slog.LevelInfo, "synthetic captured diagnostic")
		var record map[string]any
		if err := json.Unmarshal(sink.read(t), &record); err != nil || record["msg"] != "synthetic captured diagnostic" {
			t.Fatal(record, err)
		}
		// Accepted trailing work must run before the helper returns from cleanup.
		if !managedBackupDiagnostics.tryEmit(func() { close(drained) }) {
			t.Fatal("capture emitter unexpectedly full")
		}
	})
	if managedBackupDiagnostics != saturated || len(saturated) != cap(saturated) {
		t.Fatal("capture changed prior emitter")
	}
	select {
	case <-drained:
	default:
		t.Error("capture cleanup did not drain accepted work")
	}
}
