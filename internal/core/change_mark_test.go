package core

import (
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
