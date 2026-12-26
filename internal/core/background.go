package core

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"
)

// WriteAfterRead settles an implicit receipt using the request's current
// write authority. The operation is naturally idempotent and has no replay key.
func (s *Store) WriteAfterRead(ctx context.Context, scope Scope, fn func(context.Context, *sql.Tx) error) error {
	return s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := s.authorize(ctx, tx, scope, "write"); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

// BackgroundWrite is the bounded transaction boundary for trusted in-process
// supervisors. It does not authenticate a user or manufacture a user receipt.
// A domain must recheck its retained actor/configuration before external work.
// Callbacks perform local statements only and use the supplied context.
func (s *Store) BackgroundWrite(ctx context.Context, fn func(context.Context, *sql.Tx) error) error {
	return s.backgroundWrite(ctx, fn, nil)
}

// BackgroundWriteCommitStarted performs the same bounded write as BackgroundWrite.
// A false result means this call never invoked Commit. A true result with an
// error is not evidence of rollback: callers must reconcile the exact write.
func (s *Store) BackgroundWriteCommitStarted(ctx context.Context, fn func(context.Context, *sql.Tx) error) (commitStarted bool, err error) {
	err = s.backgroundWrite(ctx, fn, &commitStarted)
	return commitStarted, err
}

func (s *Store) backgroundWrite(ctx context.Context, fn func(context.Context, *sql.Tx) error, commitStarted *bool) (resultErr error) {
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
		slog.LogAttrs(ctx, slog.LevelWarn, "background_write_failed", attributes...)
	}()
	changes := &eventChanges{topics: make(map[messageTopic]struct{})}
	ctx = context.WithValue(ctx, eventChangesKey{}, changes)
	select {
	case s.admission <- struct{}{}:
		defer func() { <-s.admission }()
	case <-ctx.Done():
		return storageError(ctx.Err())
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return mutationError(ctx, err)
	}
	defer tx.Rollback()
	stage = "apply"
	if err = fn(ctx, tx); err != nil {
		return mutationError(ctx, err)
	}
	if ctx.Err() != nil {
		return storageError(ctx.Err())
	}
	stage = "commit"
	if commitStarted != nil {
		*commitStarted = true
	}
	if err = tx.Commit(); err != nil {
		return mutationError(ctx, err)
	}
	s.notifyEvents(changes)
	return nil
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
		s.readerPool.observe(s.db, time.Now())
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
	s.readerPool.observe(s.db, time.Now())
	if err != nil {
		return storageError(err)
	}
	defer tx.Rollback()
	err = fn(ctx, tx)
	if ctx.Err() != nil {
		return storageError(ctx.Err())
	}
	return mutationErrorOrNil(ctx, err)
}
