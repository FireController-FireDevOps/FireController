package core

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestChangeMarkMovesOnlyWithCommits(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mark := func() ChangeMark {
		t.Helper()
		m, err := s.ChangeMark(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := mark()
	if mark() != first {
		t.Fatal("an idle database changed its mark")
	}
	tx, err := s.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`INSERT INTO metadata(key,value) VALUES('change_mark','1')`); err != nil {
		t.Fatal(err)
	}
	if mark() != first {
		t.Fatal("an uncommitted write changed the mark")
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	second := mark()
	if second == first {
		t.Fatal("a commit kept the mark")
	}
	// A replaced connection restarts SQLite's counter; its marks must not
	// repeat an earlier one.
	_ = s.changes.conn.Close()
	s.changes.conn = nil
	if third := mark(); third == second || third == first {
		t.Fatal("a new connection repeated an old mark")
	}
}

func TestBackgroundReadRefusesWriteAndRestoresConnection(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.db.SetMaxOpenConns(1)
	if err := s.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('background_read_write','1')")
		return err
	}); err == nil {
		t.Fatal("background read accepted a write")
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM metadata WHERE key='background_read_write'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("after refused write: count=%d error=%v", count, err)
	}
	var mode int
	if err = s.db.QueryRow("PRAGMA query_only").Scan(&mode); err != nil || mode != 0 {
		t.Fatalf("pooled connection mode=%d error=%v", mode, err)
	}
}
