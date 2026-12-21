package core

import (
	"context"
	"database/sql"
	"sync"
	"time"
)

// ChangeMark identifies the committed state of the database. Two equal marks
// mean nothing was committed between them, by this store or anyone else.
type ChangeMark struct{ connection, version int64 }

// changeWatch reads PRAGMA data_version on one connection of its own. SQLite
// only defines the value between two reads on the same connection, so a
// replaced connection starts a new sequence.
type changeWatch struct {
	mu         sync.Mutex
	db         *sql.DB
	conn       *sql.Conn
	connection int64
}

// ChangeMark lets a supervisor that polls every second skip a read whose
// answer depends only on stored rows. Take the mark before the read: a commit
// during the read then shows as a new mark, never as an unnoticed change.
func (s *Store) ChangeMark(ctx context.Context) (ChangeMark, error) {
	w := &s.changes
	w.mu.Lock()
	defer w.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if w.conn == nil {
		conn, err := w.db.Conn(ctx)
		if err != nil {
			return ChangeMark{}, storageError(err)
		}
		w.conn = conn
		w.connection++
	}
	var version int64
	if err := w.conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&version); err != nil {
		_ = w.conn.Close()
		w.conn = nil
		return ChangeMark{}, storageError(err)
	}
	return ChangeMark{w.connection, version}, nil
}

func (w *changeWatch) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.conn != nil {
		_ = w.conn.Close()
		w.conn = nil
	}
	if w.db == nil {
		return nil
	}
	return w.db.Close()
}
