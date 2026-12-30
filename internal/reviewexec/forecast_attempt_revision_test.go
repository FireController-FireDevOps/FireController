package reviewexec

import (
	"database/sql"
	"fmt"
	"testing"
)

func TestOptionalForecastAttemptRevisionClassification(t *testing.T) {
	var v forecastAttemptRevision
	if err := v.Scan(int64(7)); err != nil || v != 7 {
		t.Fatalf("valid revision: %d, %v", v, err)
	}
	// Exercise the private error marker through a synthetic wrapper, without
	// writing invalid data to a retained store or running either worker.
	err := fmt.Errorf("fixture scanner: %w", v.Scan(nil))
	if !isStoredUnavailable(err, storedReviewAdmission) || v != 7 {
		t.Fatalf("missing optional revision not classified locally: %d, %v", v, err)
	}
}

func TestOptionalForecastAttemptReadsOrdinarySQLiteRevision(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `CREATE TABLE review_execution_attempts (
		id TEXT PRIMARY KEY, operation_id TEXT, project_id TEXT, provider TEXT, account TEXT,
		state TEXT, revision INTEGER NOT NULL, anchor_json TEXT, intent TEXT, external_id TEXT
	)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO review_execution_attempts VALUES
		('attempt','operation','project','provider','account','preparing',7,'null','','')`); err != nil {
		t.Fatal(err)
	}
	ordinary, err := readAttempt(ctx, db, "project", "attempt")
	if err != nil {
		t.Fatal(err)
	}
	forecast, err := readAttemptRow(ctx, db, "project", "attempt", true)
	if err != nil || forecast != ordinary || forecast.Revision != 7 {
		t.Fatalf("valid revision differs: ordinary=%+v forecast=%+v err=%v", ordinary, forecast, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readAttemptRow(ctx, db, "project", "attempt", true); err == nil || isStoredUnavailable(err, storedReviewAdmission) {
		t.Fatalf("operational closed-store error was not preserved: %v", err)
	}
}
