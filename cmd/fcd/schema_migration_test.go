package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
)

func TestDaemonSchemaMigrationTimeoutRejectsBeforeState(t *testing.T) {
	for _, value := range []string{"0", "-1s", "24h1ns", "private-invalid-duration", "9223372036854775808ns"} {
		t.Run(value, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "absent")
			args := []string{"--data-dir", dir, "--listen", "127.0.0.1:0", "--schema-migration-timeout", value,
				"--review-catalog", "must-not-load-catalog", "--github-token-file", "must-not-load-token"}
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 2 || stdout.Len() != 0 || !json.Valid(stderr.Bytes()) {
				t.Fatalf("invalid migration budget continued: code%d diagnostics%s", code, stderr.String())
			}
			if strings.Contains(stderr.String(), "private-invalid-duration") {
				t.Fatal("invalid duration leaked private argument")
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid migration budget created state", err)
			}
		})
	}
}

func TestDaemonSchemaMigrationFailurePrecedesListen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	// Refuse a newer retained version rather than modify or discard it.
	if _, err := store.DB().Exec(`UPDATE metadata SET value='3' WHERE key='schema:review_comparison'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	// If startup tries to listen before finishing schemas, the occupied socket
	// produces listen_failed instead of the required schema refusal.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--data-dir", dir, "--listen", occupied.Addr().String(), "--schema-migration-timeout", "24h"}, &stdout, &stderr)
	var diagnostic struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &diagnostic); err != nil || code != 3 || stdout.Len() != 0 || diagnostic.Error.Code != "schema_unsupported" {
		t.Fatalf("migration failure did not precede listen: code%d diagnostics%s err%v", code, stderr.String(), err)
	}
	store, err = core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var version string
	if err := store.DB().QueryRow(`SELECT value FROM metadata WHERE key='schema:review_comparison'`).Scan(&version); err != nil || version != "3" {
		t.Fatal("startup changed refused schema authority", version, err)
	}
}

func TestDaemonRefusesAnUnknownTableBeforeListening(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`CREATE TABLE coordination_extension(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--data-dir", dir, "--listen", occupied.Addr().String()}, &stdout, &stderr)
	if code != 3 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"code":"schema_invalid"`) {
		t.Fatalf("exit %d, diagnostic %q", code, stderr.String())
	}
}

func TestInstalledTypedSettingsRemainOutOfOpaqueVariables(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := opvars.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	tx, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO operator_variable_history VALUES
	 ('','settings.:review.auto_restack',1,'on','test-admin','2026-12-14T00:00:00Z'),
	 ('','operator.value',1,'ordinary','test-admin','2026-12-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := opvars.ValidateSnapshot(ctx, tx); err != nil {
		t.Fatal("valid retained setting:", err)
	}
	values, err := opvars.Effective(ctx, tx, "")
	if err != nil || len(values) != 1 || values[0].Key != "operator.value" {
		t.Fatal("opaque variable read lost its independent namespace", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE operator_variable_history SET value='invalid' WHERE key='settings.:review.auto_restack'`); err != nil {
		t.Fatal(err)
	}
	if err := opvars.ValidateSnapshot(ctx, tx); err == nil {
		t.Fatal("invalid retained setting was accepted")
	}
}
