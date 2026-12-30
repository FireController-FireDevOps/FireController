package backup

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/buildinfo"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const olderLayout = `UPDATE metadata SET value='1' WHERE key='schema:jobs'`

// writtenBy makes this test binary, which has no commit of its own, act as the
// release built from commit.
func writtenBy(t *testing.T, commit string) {
	t.Helper()
	buildinfo.NameRelease(commit)
	t.Cleanup(func() { buildinfo.NameRelease("") })
}

func releaseBundle(t *testing.T, store *core.Store, dir string) Summary {
	t.Helper()
	created, err := Create(t.Context(), store, dir, filepath.Join(t.TempDir(), "bundles"))
	if err != nil {
		t.Fatal(err)
	}
	return created
}

// resealWriter returns the bundle as a release with its layout would have
// written it: the record names commit and describes the layout it now has.
func resealWriter(t *testing.T, path, commit string, modified bool) string {
	t.Helper()
	db, err := openSnapshot(t.Context(), filepath.Join(path, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	record := writerRecord{Version: 1, BackupID: filepath.Base(path), Commit: commit, Modified: modified}
	if record.Layout, err = databaseLayout(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return restoreModifiedBundle(t, Summary{ID: filepath.Base(path), Path: path}, `UPDATE metadata SET value='`+string(body)+`' WHERE key='`+writerKey+`'`)
}

func TestBackupNamesTheReleaseThatWroteIt(t *testing.T) {
	store, dir := historyInventoryFixture(t)
	served, commit := strings.Repeat("cd34", 10), strings.Repeat("ab12", 10)
	// The writer need not be the release that last served the database.
	if err := store.RecordRelease(t.Context(), served); err != nil {
		t.Fatal(err)
	}
	writtenBy(t, commit)
	created := releaseBundle(t, store, dir)
	inspected, err := Inspect(t.Context(), created.Path)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := Restore(t.Context(), created.Path, filepath.Join(t.TempDir(), "restored"))
	if err != nil {
		t.Fatal(err)
	}
	for _, origin := range []Origin{created.Origin, inspected.Origin, restored.Origin} {
		if origin.WrittenBy != commit || !digest.MatchString(origin.DatabaseLayout) || origin != created.Origin {
			t.Fatalf("%+v", origin)
		}
	}
	var live int
	if err = store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key=?`, writerKey).Scan(&live); err != nil || live != 0 {
		t.Fatal("a backup wrote to the live database", live, err)
	}
	// The record must describe the layout found, so this one re-seals it the
	// way another release would have written it.
	other := restoreModifiedBundle(t, created, olderLayout)
	other = resealWriter(t, other, commit, false)
	_, err = Inspect(t.Context(), other)
	backupCode(t, err, "backup_invalid")
	if !errors.Is(err, ErrReleaseMismatch) || !strings.Contains(err.Error(), "jobs 1, here ") || !strings.Contains(err.Error(), "Restore it with the release that wrote it, "+commit+".") || strings.Contains(err.Error(), served) {
		t.Fatal(err)
	}
	other = resealWriter(t, other, commit, true)
	if _, err = Inspect(t.Context(), other); !errors.Is(err, ErrReleaseMismatch) || !strings.Contains(err.Error(), "A modified build of "+commit) {
		t.Fatal(err)
	}
}

func TestBackupWithoutAProvenWriterSaysVersionUnknown(t *testing.T) {
	store, dir := historyInventoryFixture(t)
	served, commit := strings.Repeat("cd34", 10), strings.Repeat("ab12", 10)
	if err := store.RecordRelease(t.Context(), served); err != nil {
		t.Fatal(err)
	}
	writtenBy(t, commit)
	created := releaseBundle(t, store, dir)
	set := func(change string) string {
		return `UPDATE metadata SET value=` + change + ` WHERE key='` + writerKey + `'`
	}
	for name, test := range map[string]struct{ change, why string }{
		"older backup":     {`DELETE FROM metadata WHERE key='` + writerKey + `'`, "it holds no record"},
		"unreadable":       {set(`'not json'`), "can't be read"},
		"newer format":     {set(`json_set(value,'$.version',2)`), "in a newer format"},
		"copied record":    {set(`json_set(value,'$.backup_id','backup_` + strings.Repeat("0", 32) + `')`), "belongs to an earlier backup"},
		"different layout": {set(`json_set(value,'$.layout','` + strings.Repeat("0", 64) + `')`), "a different database layout"},
		"no commit":        {set(`json_set(value,'$.commit','')`), "did not know its own commit"},
		"bad commit":       {set(`json_set(value,'$.commit','PRIVATE text')`), "did not know its own commit"},
	} {
		t.Run(name, func(t *testing.T) {
			// It stays restorable here, and says why its writer is unknown.
			path := restoreModifiedBundle(t, created, test.change)
			restored, err := Restore(t.Context(), path, filepath.Join(t.TempDir(), "restored"))
			if err != nil || restored.WrittenBy != "unknown" || !strings.Contains(restored.RestoreWith, "Version unknown: ") || !strings.Contains(restored.RestoreWith, test.why) {
				t.Fatalf("%+v %v", restored.Origin, err)
			}
			_, err = Inspect(t.Context(), restoreModifiedBundle(t, created, test.change+`; `+olderLayout))
			backupCode(t, err, "backup_invalid")
			if !errors.Is(err, ErrReleaseMismatch) || !strings.Contains(err.Error(), "Version unknown: ") || strings.Contains(err.Error(), commit) || strings.Contains(err.Error(), "PRIVATE") || !strings.Contains(err.Error(), "Release "+served+" last served this database, which doesn't prove it wrote this backup") {
				t.Fatal(err)
			}
		})
	}
	// Without even a serving release there is nothing to suggest.
	_, err := Inspect(t.Context(), restoreModifiedBundle(t, created, olderLayout+`; DELETE FROM metadata WHERE key IN ('release','`+writerKey+`')`))
	if !errors.Is(err, ErrReleaseMismatch) || strings.Contains(err.Error(), "last served") {
		t.Fatal(err)
	}
}

func TestSameVersionsWithOtherDefinitionsNeedARecordedWriter(t *testing.T) {
	store, dir := historyInventoryFixture(t)
	commit := strings.Repeat("ab12", 10)
	writtenBy(t, commit)
	path := restoreModifiedBundle(t, releaseBundle(t, store, dir), `CREATE TABLE other_release(id TEXT)`)
	// Nothing proves another release made this table: it may be damage.
	_, err := Inspect(t.Context(), path)
	backupCode(t, err, "backup_invalid")
	if !errors.Is(err, ErrLayoutUnproven) || errors.Is(err, ErrReleaseMismatch) || !strings.Contains(err.Error(), "Version unknown: ") {
		t.Fatal(err)
	}
	path = resealWriter(t, path, commit, false)
	if _, err = Inspect(t.Context(), path); !errors.Is(err, ErrReleaseMismatch) || !strings.Contains(err.Error(), "wrote it, "+commit) {
		t.Fatal(err)
	}
}

func TestRecordReleaseForgetsAnUnknownBuildsPredecessor(t *testing.T) {
	store, _ := historyInventoryFixture(t)
	for _, commit := range []string{strings.Repeat("ab12", 10), ""} {
		if err := store.RecordRelease(t.Context(), commit); err != nil {
			t.Fatal(err)
		}
	}
	var left int
	if err := store.DB().QueryRow(`SELECT count(*) FROM metadata WHERE key=?`, core.ReleaseKey).Scan(&left); err != nil || left != 0 {
		t.Fatal(left, err)
	}
}
