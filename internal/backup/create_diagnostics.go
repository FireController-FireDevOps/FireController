package backup

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// Only fixed stage names and aggregate quantities enter diagnostics. Never log
// errors, paths, manifests, identities or capture content.
type createDiagnostics struct {
	ctx           context.Context
	phase         string
	started       time.Time
	databaseBytes int64
	captureBytes  int64
	captures      int
}

func beginCreateDiagnostics(ctx context.Context, phase string) *createDiagnostics {
	// Preserve existing nil-context refusal without diagnostics panicking.
	if ctx == nil {
		ctx = context.Background()
	}
	d := &createDiagnostics{ctx: ctx}
	d.start(phase)
	return d
}
func (d *createDiagnostics) start(phase string) {
	d.phase, d.started = phase, time.Now()
	d.emit("Backup creation phase started", "phase", phase)
}
func (d *createDiagnostics) next(phase string) {
	d.finish(nil)
	d.start(phase)
}
func (d *createDiagnostics) finish(err error) {
	d.emit("Backup creation phase outcome",
		"phase", d.phase, "duration_ms", time.Since(d.started).Milliseconds(),
		"database_bytes", d.databaseBytes, "captures_copied", d.captures, "capture_bytes_copied", d.captureBytes,
		"failed", err != nil, "deadline_exceeded", errors.Is(d.ctx.Err(), context.DeadlineExceeded),
		"cancelled", errors.Is(d.ctx.Err(), context.Canceled))
}

// Best-effort managed diagnostics must not keep a scheduler worker or its
// phase lease waiting for a logging sink. One consumer preserves accepted
// ordering; once the small queue fills, later advisory records are dropped.
type backupDiagnosticEmitter chan func()

var managedBackupDiagnostics = newBackupDiagnosticEmitter(8)

func newBackupDiagnosticEmitter(capacity int) backupDiagnosticEmitter {
	emitter := make(backupDiagnosticEmitter, capacity)
	go func() {
		for deliver := range emitter {
			deliver()
		}
	}()
	return emitter
}

func (e backupDiagnosticEmitter) tryEmit(deliver func()) bool {
	select {
	case e <- deliver:
		return true
	default:
		return false
	}
}

func emitManagedBackupDiagnostic(ctx context.Context, level slog.Level, message string, fields ...any) {
	logger := slog.Default()
	ctx = context.WithoutCancel(ctx)
	managedBackupDiagnostics.tryEmit(func() { logger.Log(ctx, level, message, fields...) })
}

func (d *createDiagnostics) emit(message string, fields ...any) {
	if d.phase == "growth_admission" {
		emitManagedBackupDiagnostic(d.ctx, slog.LevelInfo, message, fields...)
		return
	}
	slog.InfoContext(context.WithoutCancel(d.ctx), message, fields...)
}
