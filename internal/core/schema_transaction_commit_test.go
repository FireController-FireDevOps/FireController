package core

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"
)

type schemaTxCommitConnector struct {
	schemaCommitReturnConnector
	beforeCommit, afterCommit func()
}

func (c schemaTxCommitConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.schemaCommitReturnConnector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return schemaTxCommitConn{conn.(schemaCommitReturnConn), c.beforeCommit, c.afterCommit}, nil
}

type schemaTxCommitConn struct {
	schemaCommitReturnConn
	beforeCommit, afterCommit func()
}

func (c schemaTxCommitConn) Begin() (driver.Tx, error) {
	tx, err := c.Conn.Begin()
	if err != nil {
		return nil, err
	}
	return schemaTxWithCommitDelay{tx, c.beforeCommit, c.afterCommit}, nil
}

type schemaTxWithCommitDelay struct {
	driver.Tx
	beforeCommit, afterCommit func()
}

func (tx schemaTxWithCommitDelay) Commit() error {
	if tx.beforeCommit != nil {
		tx.beforeCommit()
	}
	err := tx.Tx.Commit()
	if err == nil && tx.afterCommit != nil {
		tx.afterCommit()
	}
	return err
}

func TestSchemaTransactionCommitUsesSQLiteDecision(t *testing.T) {
	for _, tc := range []struct {
		name           string
		beforeDecision bool
	}{
		{"before SQLite decision leaves v7", true},
		{"after SQLite decision preserves v8", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openSchemaTestStore(t)
			var seq int
			var name, path string
			if err := s.DB().QueryRow("PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
				t.Fatal(err)
			}
			clock := &unpublishedAdmissionDeadline{t.Context(), time.Now().Add(time.Hour)}
			expire := func() { clock.deadline = time.Now() }
			u := databaseURL(path)
			u.RawQuery = "_txlock=exclusive"
			connector := schemaTxCommitConnector{schemaCommitReturnConnector: schemaCommitReturnConnector{driver: s.writer.Driver(), dsn: u.String()}}
			if tc.beforeDecision {
				connector.beforeCommit = expire
			} else {
				connector.afterCommit = expire
			}
			db := sql.OpenDB(connector)
			defer db.Close()
			conn, err := db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := conn.ExecContext(t.Context(), "PRAGMA user_version=7"); err != nil {
				t.Fatal(err)
			}
			tx, err := conn.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(t.Context(), "PRAGMA user_version=8"); err != nil {
				t.Fatal(err)
			}
			rolledBack, err := CommitSchemaTransaction(clock, conn, tx)
			want := 8
			if tc.beforeDecision {
				want = 7
				if !rolledBack || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("wanted a confirmed decision-time rollback: %t, %v", rolledBack, err)
				}
			} else if rolledBack || err != nil {
				t.Fatalf("authorized commit failed: %t, %v", rolledBack, err)
			}
			var version int
			if err := conn.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil || version != want {
				t.Fatalf("durable version = %d, want %d: %v", version, want, err)
			}
		})
	}
}

func TestCheckPrivateDataDirectoryRejectsBlankPath(t *testing.T) {
	var failure *Error
	if err := CheckPrivateDataDirectory(" \t "); !errors.As(err, &failure) ||
		failure.Code != "configuration_invalid" || failure.Message != "A private data directory is required." {
		t.Fatalf("not a blank-path refusal: %v", err)
	}
}
