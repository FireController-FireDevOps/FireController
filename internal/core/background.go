package core

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

type backgroundWriteDiagnostic struct {
	logger     *slog.Logger
	attributes []slog.Attr
}

var backgroundWriteDiagnostics = make(chan backgroundWriteDiagnostic, 64)

func init() {
	go func() {
		for diagnostic := range backgroundWriteDiagnostics {
			diagnostic.logger.LogAttrs(context.Background(), slog.LevelWarn, "background_write_failed", diagnostic.attributes...)
		}
	}()
}

// BackgroundWrite is the bounded transaction boundary for trusted in-process
// supervisors. It does not authenticate a user or manufacture a user receipt.
// A domain must recheck its retained actor/configuration before external work.
// Callbacks perform local statements only and use the supplied context.
func (s *Store) BackgroundWrite(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	return s.backgroundWrite(ctx, fn, nil)
}

// WriteAfterRead settles a naturally idempotent implicit receipt using the
// request's current authority in the same write transaction. It creates no
// replay key. Callers still validate the exact domain-specific target.
func (s *Store) WriteAfterRead(ctx context.Context, scope Scope, fn func(context.Context, *sql.Tx) error) error {
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		permission := "write"
		if scope.admin {
			permission = "admin"
		}
		if err := s.authorize(ctx, tx, scope, permission); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

// BackgroundWriteCommitStarted performs the same bounded write as BackgroundWrite.
// A false result means this call never invoked Commit. A true result with an
// error is not evidence of rollback: callers must reconcile the exact write.
func (s *Store) BackgroundWriteCommitStarted(ctx context.Context, fn func(context.Context, *sql.Tx) error) (commitStarted bool, err error) {
	err = s.backgroundWriteWithCommitStarted(ctx, fn, nil, &commitStarted)
	return commitStarted, err
}

func (s *Store) backgroundWrite(ctx context.Context, fn func(context.Context, *sql.Tx) error, admissionFailure func(error) error) error {
	return s.backgroundWriteWithCommitStarted(ctx, fn, admissionFailure, nil)
}

func (s *Store) backgroundWriteWithCommitStarted(ctx context.Context, fn func(context.Context, *sql.Tx) error, admissionFailure func(error) error, commitStarted *bool) (resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	started := time.Now()
	stage := "begin"
	var err error
	// Emit after rollback and writer release. Public errors remain sanitized,
	// and expected budget or lock contention does not generate another log.
	defer func() {
		var failure *Error
		if !errors.As(resultErr, &failure) || failure.Code != "storage_unavailable" {
			return
		}
		attributes := []slog.Attr{
			slog.String("stage", stage),
			slog.Int64("elapsed_ms", time.Since(started).Milliseconds()),
		}
		var coded interface{ Code() int }
		switch {
		case errors.As(err, &coded):
			code := coded.Code()
			attributes = append(attributes, slog.String("cause", "sqlite"), slog.Int("sqlite_code", code), slog.Int("sqlite_primary_code", code&255))
		case errors.Is(err, sql.ErrTxDone):
			attributes = append(attributes, slog.String("cause", "transaction_done"))
		default:
			attributes = append(attributes, slog.String("cause", "unknown"))
		}
		// The sink is best effort: a blocked or full logger cannot hold up
		// the caller after the write already rolled back or failed.
		select {
		case backgroundWriteDiagnostics <- backgroundWriteDiagnostic{slog.Default(), attributes}:
		default:
		}
	}()
	changes := &eventChanges{topics: make(map[messageTopic]struct{})}
	ctx = context.WithValue(ctx, eventChangesKey{}, changes)
	select {
	case s.admission <- struct{}{}:
		defer func() { <-s.admission }()
	case <-ctx.Done():
		failure := backgroundStorageError(ctx.Err())
		if admissionFailure != nil {
			return admissionFailure(failure)
		}
		return failure
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return backgroundWriteBoundaryError(ctx, err, true)
	}
	defer tx.Rollback()
	changes.tx = tx
	stage = "apply"
	if err = fn(s.callbackContext(ctx), tx); err != nil {
		return backgroundWriteError(ctx, err)
	}
	if ctx.Err() != nil {
		return backgroundStorageError(ctx.Err())
	}
	stage = "commit"
	if commitStarted != nil {
		*commitStarted = true
	}
	if err = tx.Commit(); err != nil {
		return backgroundWriteBoundaryError(ctx, err, true)
	}
	s.notifyEvents(changes)
	return nil
}

// Trusted background writers must not turn an independent callback or driver
// failure into an observed cancellation just because their deadline raced it.
// Public mutation normalization remains unchanged.
func backgroundWriteError(ctx context.Context, err error) error {
	return backgroundWriteBoundaryError(ctx, err, false)
}

func backgroundWriteBoundaryError(ctx context.Context, err error, driverFailure bool) error {
	// A trusted callback may already have recorded its stop before
	// transaction cleanup. Normalize the public error without losing that
	// reason or exposing the original callback error.
	switch stop := backupphase.RecordedStop(err); stop {
	case backupphase.CallerStop, backupphase.DeployStop:
		return stop.With(storageError(context.Canceled))
	case backupphase.TimeoutStop:
		return stop.With(storageError(context.DeadlineExceeded))
	}
	if cause := ctx.Err(); cause != nil && backgroundErrorOnly(err, func(leaf error) bool {
		return errors.Is(leaf, cause) || errors.Is(leaf, sql.ErrTxDone) ||
			backgroundClassifiedStopCause(leaf) == cause
	}) {
		return backgroundStorageError(cause)
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if backgroundErrorOnly(err, func(leaf error) bool {
			return errors.Is(leaf, cause) || backgroundClassifiedStopCause(leaf) == cause
		}) {
			return backgroundStorageError(cause)
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || backgroundHasClassifiedStop(err) {
		// A cancellation joined with another failure is not exclusive proof
		// of cancellation. Retain a safe failure without exposing raw errors.
		return storageError(nil)
	}
	if ctx.Err() != nil {
		// Cancellation raced an independent failure. Preserve a single
		// already-public domain/storage error, but never its private wrapper
		// text or an arbitrary joined error's first classification.
		for current := err; current != nil; current = errors.Unwrap(current) {
			switch current := current.(type) {
			case interface{ Unwrap() []error }:
				return storageError(nil)
			case *Error:
				return current
			case *classifiedStorageOverload:
				return current
			}
		}
		return storageError(err)
	}
	// Transaction begin and commit failures are storage failures even if the
	// driver supplies no recognized sentinel or code. Callback errors retain
	// their existing uncanceled-domain contract.
	if driverFailure {
		return storageError(err)
	}
	return mutationError(context.WithoutCancel(ctx), err)
}

// Only the exact internal marker stores independently observed provenance.
func backgroundClassifiedStopCause(err error) error {
	if stored, ok := err.(*classifiedStorageOverload); ok {
		switch stored.cause {
		case "canceled":
			return context.Canceled
		case "deadline":
			return context.DeadlineExceeded
		}
	}
	return nil
}

func backgroundHasClassifiedStop(err error) bool {
	if backgroundClassifiedStopCause(err) != nil {
		return true
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			if backgroundHasClassifiedStop(child) {
				return true
			}
		}
		return false
	}
	if err == nil {
		return false
	}
	return backgroundHasClassifiedStop(errors.Unwrap(err))
}

// Keep a positively observed deadline distinct from cancellation and busy
// overload. The normalized public error deliberately contains no raw cause.
func backgroundStorageError(cause error) error {
	err := storageError(cause)
	if cause == context.DeadlineExceeded {
		return backupphase.TimeoutStop.With(err)
	}
	return err
}

func backgroundErrorOnly(err error, leaf func(error) bool) bool {
	if err == nil {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		children := joined.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !backgroundErrorOnly(child, leaf) {
				return false
			}
		}
		return true
	}
	// The caller has already handled unanimous recorded stops. Never
	// reinterpret an individual record's sanitized underlying error
	// when a join did not establish that consensus.
	if backupphase.RecordedStop(err) != backupphase.NoStop {
		return false
	}
	if leaf(err) && backgroundClassifiedStopCause(err) != nil {
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok && wrapped.Unwrap() != nil {
		return backgroundErrorOnly(wrapped.Unwrap(), leaf)
	}
	return leaf(err)
}

func mutationErrorOrNil(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	return mutationError(ctx, err)
}

// backgroundReadTimeout bounds one trusted supervisor snapshot read. It holds
// a reader connection, never the single writer.
const backgroundReadTimeout = 10 * time.Second

// BackgroundRead reads one consistent snapshot for a trusted in-process
// supervisor without taking the writer. Like BackgroundWrite it authenticates
// nobody; callbacks run local queries only and must not write.
func (s *Store) BackgroundRead(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	ctx, cancel := context.WithTimeout(ctx, backgroundReadTimeout)
	defer cancel()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		s.readerPool.observe(s.db, time.Now)
		return storageError(err)
	}
	defer conn.Close()
	// modernc's ReadOnly option selects a deferred transaction, but does
	// not prohibit writing. Restore or discard this pooled connection on exit.
	defer restorePreviewConnection(conn)
	if _, err = conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return storageError(err)
	}
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	s.readerPool.observe(s.db, time.Now)
	if err != nil {
		return storageError(err)
	}
	defer tx.Rollback()
	err = fn(s.callbackContext(ctx), tx)
	if ctx.Err() != nil {
		return storageError(ctx.Err())
	}
	return mutationErrorOrNil(ctx, err)
}
