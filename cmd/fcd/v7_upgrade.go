package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/benhook1013/FireController/internal/backup"
	"github.com/benhook1013/FireController/internal/core"
)

const installedSchemaVersion = 7

// This is the structural fingerprint of a fresh v7 catalog made by the
// installed writer at 2e1e129d2. Application data is absent from the fingerprint.
const installedV7Catalog = "4d47f8390572e59bebf7d0fddc948e2e02140245cfef1a1bc7b784d6757856f0"

type catalogObject struct {
	kind, name, table, ddl string
}

type catalogReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func upgradeInstalledV7(ctx context.Context, dir string, budget time.Duration, option core.OpenOption) error {
	path, err := filepath.Abs(filepath.Join(dir, "firecontroller.sqlite"))
	if err != nil {
		return v7Invalid("The installed database path is unavailable.")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return v7Invalid("The installed database file is unavailable or unsafe.")
	}
	reader, err := openCutoverDB(path, "ro")
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	var version int
	err = reader.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	err = errors.Join(err, reader.Close())
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if version != installedSchemaVersion {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	staging, err := os.MkdirTemp("", "firecontroller-v7-catalog-")
	if err != nil {
		return v7Invalid("The current catalog could not be prepared for the v7 transition.")
	}
	defer os.RemoveAll(staging)
	template, err := core.Open(ctx, staging, option)
	if err != nil {
		return err
	}
	defer template.Close()
	if err = ensureDaemonStorage(ctx, template, true); err != nil {
		return err
	}

	db, err := openCutoverDB(path, "rw")
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	defer tx.Rollback()
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return core.NormalizeStorageError(err)
	}
	if version == core.BaseSchemaVersion {
		return nil
	}
	if version != installedSchemaVersion {
		return v7Invalid("The source schema changed before the v7 transition could begin.")
	}
	source, err := readCutoverCatalog(ctx, tx)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if cutoverCatalogFingerprint(source) != installedV7Catalog {
		return v7Invalid("The installed database does not match the supported v7 catalog.")
	}
	target, err := readCutoverCatalog(ctx, template.DB())
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if err = applyV7Catalog(ctx, tx, template.DB(), source, target); err != nil {
		return core.NormalizeStorageError(err)
	}
	if err = prepareV7RetainedData(ctx, tx, template.DB()); err != nil {
		return core.NormalizeStorageError(err)
	}
	var violation bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&violation); err != nil {
		return core.NormalizeStorageError(err)
	}
	if violation {
		return v7Invalid("The transitioned catalog contains invalid retained relationships.")
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", core.BaseSchemaVersion)); err != nil {
		return core.NormalizeStorageError(err)
	}
	if err = backup.ValidateInstalledV7Destination(ctx, tx); err != nil {
		return err
	}
	return core.NormalizeStorageError(tx.Commit())
}

func v7Invalid(message string) error { return core.Fail("schema_unsupported", message, 500) }

func openCutoverDB(path, mode string) (*sql.DB, error) {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: url.Values{
		"mode": {mode}, "_txlock": {"exclusive"},
		"_pragma": {"foreign_keys(0)", "synchronous(FULL)", "busy_timeout(0)"},
	}.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if db != nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func readCutoverCatalog(ctx context.Context, q catalogReader) ([]catalogObject, error) {
	rows, err := q.QueryContext(ctx, `SELECT type,name,tbl_name,sql FROM sqlite_schema
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY type,name LIMIT 1025`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	objects := make([]catalogObject, 0, 512)
	for rows.Next() {
		var object catalogObject
		if err = rows.Scan(&object.kind, &object.name, &object.table, &object.ddl); err != nil {
			return nil, err
		}
		if len(objects) >= 1024 {
			return nil, v7Invalid("The database catalog exceeds the supported v7 transition bounds.")
		}
		objects = append(objects, object)
	}
	return objects, rows.Err()
}

func cutoverCatalogFingerprint(objects []catalogObject) string {
	h := sha256.New()
	h.Write([]byte("FireController-v7-catalog-v1\x00"))
	for _, object := range objects {
		for _, field := range []string{object.kind, object.name, object.table, object.ddl} {
			h.Write([]byte(field))
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}
