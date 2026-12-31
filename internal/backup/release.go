package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/buildinfo"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// ErrReleaseMismatch marks a backup with another release's database layout.
// Only a release with that same layout can restore it.
var ErrReleaseMismatch = errors.New("backup has another release's database layout")

// ErrLayoutUnproven marks a backup whose layout versions match this release
// while its table definitions don't, with no usable record of who wrote it.
// It may come from another release or be damaged, so it earns no exemption.
var ErrLayoutUnproven = errors.New("backup layout has no proven release")

var (
	releaseCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	layoutDomain  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
)

const (
	maxLayoutDifferences = 6
	// writerKey holds the writerRecord in a snapshot's metadata table. Being in
	// the database file, it is covered by the manifest's hash, and releases
	// that don't know it ignore it.
	writerKey            = "backup:writer"
	maxWriterRecordBytes = 1024
	writerUnknown        = "unknown"
)

// writerRecord says which program wrote one backup and the layout it wrote.
// BackupID ties it to that backup: a restored database keeps its record, and
// an older release copies it unchanged into the backups it makes.
type writerRecord struct {
	Version  int    `json:"version"`
	BackupID string `json:"backup_id"`
	Commit   string `json:"commit"`
	Modified bool   `json:"modified"`
	Layout   string `json:"layout"`
}

// Origin is what a backup proves about the release that wrote it. It is read
// from the backup itself. The live database's record of the last managed backup
// leaves it out, because each release accepts that record only in the exact
// form it writes: with new fields there, neither the release before nor the
// one after could start on the other's record.
type Origin struct {
	// WrittenBy is the writer's commit, or "unknown".
	WrittenBy string `json:"written_by,omitempty"`
	// DatabaseLayout is a fingerprint of the schema versions and definitions.
	DatabaseLayout string `json:"database_layout,omitempty"`
	// RestoreWith says in words which release to use, and why if unknown.
	RestoreWith string `json:"restore_with,omitempty"`
}

// backupWriter is what this backup's own record proves. unknown says why it
// proves nothing; lastServed is then only a hint, never the writer.
type backupWriter struct {
	commit, layout, unknown, lastServed string
	modified                            bool
}

// databaseLayout fingerprints the schema versions and every schema object. The
// table a restore adds is left out, so a restored copy keeps its fingerprint.
func databaseLayout(ctx context.Context, db sqlReader) (string, error) {
	var base int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&base); err != nil {
		return "", snapshotReadError(ctx, db, err, unavailable())
	}
	versions, _, err := readDomainVersions(ctx, db)
	if err != nil {
		return "", err
	}
	objects, err := core.ReadSchemaObjects(ctx, db)
	if err != nil {
		return "", snapshotReadError(ctx, db, err, invalid())
	}
	delete(versions, core.RestoreHistoryDomain)
	delete(objects, "restore_history")
	delete(objects, "sqlite_autoindex_restore_history_1")
	// Maps encode in key order.
	body, err := json.Marshal(struct {
		Base     int
		Versions map[string]int
		Objects  map[string]core.SchemaObject
	}{base, versions, objects})
	if err != nil {
		return "", invalid()
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

// recordWriter stores this program's commit and the snapshot's layout in a
// staged snapshot, before the snapshot is hashed. The live database is not
// touched. Staging is discarded on any failure, so it needs no disk journal.
func recordWriter(ctx context.Context, path, backupID string) error {
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	u.RawQuery = url.Values{"mode": {"rw"}, "_pragma": {"journal_mode(MEMORY)", "synchronous(FULL)", "busy_timeout(0)"}}.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return unavailable()
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	record := writerRecord{Version: 1, BackupID: backupID}
	record.Commit, record.Modified = buildinfo.Release()
	if record.Layout, err = databaseLayout(ctx, db); err != nil {
		return err
	}
	body, err := json.Marshal(record)
	if err != nil {
		return unavailable()
	}
	if _, err = db.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, writerKey, string(body)); err != nil {
		return retentionReadError(ctx, err)
	}
	if db.Close() != nil {
		return unavailable()
	}
	return nil
}

// readWriter reads the record of one backup. Without an ID the database is an
// installation, and only the backup it was restored from can have a record.
func readWriter(ctx context.Context, db sqlReader, backupID string) (backupWriter, error) {
	var w backupWriter
	metadata := func(key string) (string, error) {
		var value sql.NullString
		err := db.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(value AS BLOB))<=? THEN value ELSE '' END FROM metadata WHERE key=?`, maxWriterRecordBytes, key).Scan(&value)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", snapshotReadError(ctx, db, err, invalid())
		}
		return value.String, nil
	}
	var err error
	if w.layout, err = databaseLayout(ctx, db); err != nil {
		return w, err
	}
	if backupID == "" {
		if backupID, err = metadata("restore:bundle_id"); err != nil {
			return w, err
		}
	}
	body, err := metadata(writerKey)
	if err != nil {
		return w, err
	}
	served, err := metadata(core.ReleaseKey)
	if err != nil {
		return w, err
	}
	if releaseCommit.MatchString(served) {
		w.lastServed = served
	}
	var r writerRecord
	switch {
	case body == "":
		w.unknown = "it holds no record of the release that wrote it"
	case json.Unmarshal([]byte(body), &r) != nil || r.Version < 1:
		w.unknown = "its record of the release that wrote it can't be read"
	case r.Version > 1:
		w.unknown = "its record of the release that wrote it is in a newer format"
	case r.BackupID != backupID:
		w.unknown = "its record of a release belongs to an earlier backup"
	case r.Layout != w.layout:
		w.unknown = "its record of a release describes a different database layout"
	case !releaseCommit.MatchString(r.Commit):
		w.unknown = "the program that wrote it did not know its own commit"
	default:
		w.commit, w.modified = r.Commit, r.Modified
	}
	return w, nil
}

// advice completes a refusal: which release to use, or why nobody can tell.
func (w backupWriter) advice() string {
	switch {
	case w.commit != "" && w.modified:
		return "A modified build of " + w.commit + " wrote it, so that commit may not match it. Restore only with a build whose backup-inspect accepts it."
	case w.commit != "":
		return "Restore it with the release that wrote it, " + w.commit + "."
	case w.lastServed != "":
		return "Version unknown: " + w.unknown + ". Release " + w.lastServed + " last served this database, which doesn't prove it wrote this backup. Try that release first, and restore only if its backup-inspect accepts it."
	}
	return "Version unknown: " + w.unknown + "."
}

// origin reports a copy that has passed this release's own checks.
func (w backupWriter) origin() Origin {
	const here = "The release you are running has the same database layout and can restore it."
	o := Origin{WrittenBy: writerUnknown, DatabaseLayout: w.layout}
	switch {
	case w.commit != "" && w.modified:
		o.WrittenBy = w.commit
		o.RestoreWith = "Written by a modified build of this commit. " + here
	case w.commit != "":
		o.WrittenBy = w.commit
		o.RestoreWith = "Use the release named in written_by, or the one you are running: it has the same database layout."
	default:
		o.RestoreWith = "Version unknown: " + w.unknown + ". " + here
	}
	return o
}

func readOrigin(ctx context.Context, dataDir, backupID string) (Origin, error) {
	db, err := openSnapshot(ctx, filepath.Join(dataDir, "firecontroller.sqlite"))
	if err != nil {
		return Origin{}, err
	}
	defer db.Close()
	w, err := readWriter(ctx, db, backupID)
	return w.origin(), err
}

// releaseMismatch says how the layout versions differ and which release the
// backup needs. Text from the backup is printed only when it has the expected
// shape.
func releaseMismatch(ctx context.Context, db sqlReader, backupID string, base int, versions map[string]int) error {
	want := core.BaselineDomainVersions()
	var differences []string
	if base != core.SchemaVersion {
		differences = append(differences, fmt.Sprintf("base %d, here %d", base, core.SchemaVersion))
	}
	domains := maps.Clone(want)
	maps.Copy(domains, versions)
	for _, domain := range slices.Sorted(maps.Keys(domains)) {
		if domain == core.RestoreHistoryDomain || versions[domain] == want[domain] || !layoutDomain.MatchString(domain) {
			continue
		}
		differences = append(differences, fmt.Sprintf("%s %d, here %d", domain, versions[domain], want[domain]))
	}
	if extra := len(differences) - maxLayoutDifferences; extra > 0 {
		differences = append(differences[:maxLayoutDifferences], fmt.Sprintf("and %d more", extra))
	}
	w, err := readWriter(ctx, db, backupID)
	if err != nil {
		return err
	}
	return errors.Join(refusal("This backup has another release's database layout ("+strings.Join(differences, "; ")+"). "+w.advice()), ErrReleaseMismatch)
}

// definitionMismatch covers equal versions with different table definitions.
// Only a record of exactly these definitions proves that a release wrote them;
// otherwise the copy may be damaged.
func definitionMismatch(ctx context.Context, db sqlReader, backupID string) error {
	w, err := readWriter(ctx, db, backupID)
	if err != nil {
		return err
	}
	kind := ErrLayoutUnproven
	if w.commit != "" {
		kind = ErrReleaseMismatch
	}
	return errors.Join(refusal("This backup has this release's layout versions but different table definitions. "+w.advice()), kind)
}

func refusal(message string) error {
	return core.Fail("backup_invalid", message+" See docs/restore-old-backup.md.", 400)
}
