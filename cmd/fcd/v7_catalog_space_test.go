package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestV7StagesRetainedRowsInMainNotTemp(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "synthetic.sqlite")
	db, err := openCutoverDB(path, "rwc")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const chunk = 1 << 20
	rows := 2
	if os.Getenv("FC_TEST_LARGE_V7_COPY") == "1" {
		rows = 72
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE retained (id INTEGER PRIMARY KEY,payload BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (
 SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?
 ) INSERT INTO retained SELECT i,zeroblob(?) FROM n`, rows, chunk); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	qInt := func(query string) int64 {
		t.Helper()
		var value int64
		if err := tx.QueryRowContext(ctx, query).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	tempStore := qInt("PRAGMA temp_store")
	tempBefore := qInt("PRAGMA temp.page_count")
	mainBefore := qInt("PRAGMA main.page_count")
	if _, err := stageV7Table(ctx, tx, "retained", "id,payload"); err != nil {
		t.Fatal(err)
	}
	if got := qInt("SELECT sum(length(payload)) FROM main.v7_copy_retained"); got != int64(rows*chunk) {
		t.Fatalf("staged bytes = %d, want %d", got, rows*chunk)
	}
	tempAfter := qInt("PRAGMA temp.page_count")
	if tempAfter != tempBefore {
		t.Fatalf("full retained copy grew SQLite TEMP: %d -> %d pages", tempBefore, tempAfter)
	}
	mainBytes := (qInt("PRAGMA main.page_count") - mainBefore) * qInt("PRAGMA main.page_size")
	if mainBytes < int64(rows*chunk) {
		t.Fatalf("main staging grew by %d bytes, below %d-byte test data", mainBytes, rows*chunk)
	}
	for _, suffix := range []string{"", "-journal", "-wal"} {
		if info, err := os.Stat(path + suffix); err == nil {
			t.Logf("database volume %s size during staging: %d bytes", fmt.Sprintf("synthetic.sqlite%s", suffix), info.Size())
		}
	}
	t.Logf("temp_store=%d, SQLite TEMP pages %d -> %d, main allocation +%d bytes", tempStore, tempBefore, tempAfter, mainBytes)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name='v7_copy_retained'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("scratch table not rolled back: count=%d, err=%v", count, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM retained").Scan(&count); err != nil || count != rows {
		t.Fatalf("retained source changed: count=%d, err=%v", count, err)
	}
}

func TestV7ReadPositionsAcceptsEmptyQueue(t *testing.T) {
	ctx := t.Context()
	db, err := openCutoverDB(filepath.Join(t.TempDir(), "empty.sqlite"), "rwc")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE review_active_queue_positions (
		project_id TEXT NOT NULL, version_id TEXT NOT NULL, position INTEGER NOT NULL, number INTEGER NOT NULL,
		PRIMARY KEY(project_id,version_id,position))`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	emptyID := fmt.Sprintf("%x", sha256.Sum256([]byte("[]")))
	pairs, err := readV7QueuePositions(ctx, tx, v7QueueVersion{project: "synthetic", id: emptyID, count: 0})
	if err != nil || pairs == nil || len(pairs) != 0 {
		t.Fatalf("valid empty positions = %v, err = %v", pairs, err)
	}
}
