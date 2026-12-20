package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"

	sqlite "modernc.org/sqlite"
)

func TestScopedFixtureLogicalFullLeavesFreeSpace(t *testing.T) {
	dir := t.TempDir()
	requireFree := func() {
		t.Helper()
		var volume syscall.Statfs_t
		if err := syscall.Statfs(dir, &volume); err != nil {
			t.Fatal(err)
		}
		if uint64(volume.Bavail)*uint64(volume.Bsize) <= 4*block {
			t.Fatal("disposable control has insufficient independent free space")
		}
	}
	requireFree()
	db, err := sql.Open("sqlite", filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var mode string
	if err = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("WAL setup: %q %v", mode, err)
	}
	if _, err = db.Exec("CREATE TABLE pressure(body BLOB)"); err != nil {
		t.Fatal(err)
	}
	var pages, cap int
	if err = db.QueryRow("PRAGMA main.page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("PRAGMA main.max_page_count=" + strconv.Itoa(pages)).Scan(&cap); err != nil || cap != pages {
		t.Fatalf("page-count control not established: %d %d %v", pages, cap, err)
	}
	_, err = db.Exec("INSERT INTO main.pressure VALUES(zeroblob(?))", block)
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code()&255 != 13 {
		t.Fatalf("wanted SQLITE_FULL, got %v", err)
	}
	requireFree()
}
