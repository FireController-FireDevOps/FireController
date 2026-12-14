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
	"sort"
	"strings"
	"time"

	"github.com/benhook1013/FireController/internal/backup"
	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/instancehealth"
)

const installedSchemaVersion = 7

// This is the structural fingerprint of a fresh v7 catalog made by the
// installed writer at afae585e4. Application data is absent from the fingerprint.
const installedV7Catalog = "750c3e08763fa354a3280de3a6740caba7a1f73faac68e2c6ac6335325b16137"
const installedV7Stamps = "f546ca729e460fc891b1f9082fbb09b8cddf8259fee873f09ef491cfa03af1f1"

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
	stamps, err := readCutoverStamps(ctx, tx)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if cutoverStampFingerprint(stamps) != installedV7Stamps {
		return v7Invalid("The installed database does not have the supported v7 domain stamps.")
	}
	if err = validateV7OAuthDigests(ctx, tx); err != nil {
		return err
	}
	if err = validateV7HostedReservations(ctx, tx); err != nil {
		return err
	}
	target, err := readCutoverCatalog(ctx, template.DB())
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if err = applyV7Catalog(ctx, tx, template.DB(), source, target); err != nil {
		return core.NormalizeStorageError(err)
	}
	if err = instancehealth.BackfillInstalledV7ReportIdentity(ctx, tx); err != nil {
		return err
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

func validateV7OAuthDigests(ctx context.Context, tx *sql.Tx) error {
	var conflict bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM oauth_access_tokens a JOIN credentials c ON c.token_sha256=a.token_sha256
	) OR EXISTS(
		SELECT 1 FROM (
			SELECT client_id,refresh_sha256 AS digest FROM oauth_grants
			UNION ALL
			SELECT client_id,previous_refresh_sha256 FROM oauth_grants WHERE previous_refresh_sha256<>''
		) GROUP BY client_id,digest HAVING count(*)>1
	)`).Scan(&conflict)
	if err != nil {
		return core.NormalizeStorageError(err)
	}
	if conflict {
		return v7Invalid("The installed database contains overlapping retained OAuth credential digests.")
	}
	return nil
}

// The target serializes all Hosted reservations for an account and repository.
// Existing reservations can represent in-flight provider work. Stop before
// changing the database if the installed rows cannot all be carried forward.
func validateV7HostedReservations(ctx context.Context, tx *sql.Tx) error {
	var overlapping bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM review_execution_reservations WHERE action_class='hosted'
		GROUP BY provider,account,repository_id HAVING count(*)>1
	)`).Scan(&overlapping); err != nil {
		return core.NormalizeStorageError(err)
	}
	if overlapping {
		return v7Invalid("The installed database has overlapping Hosted execution reservations for an account and repository.")
	}
	return nil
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
	rows, err := q.QueryContext(ctx, `SELECT type,name,tbl_name,CASE WHEN octet_length(sql)<=131072 THEN sql END FROM sqlite_schema
		WHERE sql IS NOT NULL AND name NOT GLOB 'sqlite_*' ORDER BY type,name LIMIT 1025`)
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

func cutoverStampFingerprint(stamps map[string]string) string {
	keys := make([]string, 0, len(stamps))
	for key := range stamps {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte("FireController-v7-stamps-v1\x00"))
	for _, key := range keys {
		h.Write([]byte(key))
		h.Write([]byte{0})
		h.Write([]byte(stamps[key]))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
