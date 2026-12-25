// Package search finds a project's jobs, notes and review findings by their
// words. The word index is a disposable side file: it is not backed up, holds
// no text of its own, and is rebuilt from the database whenever it is missing.
package search

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	// indexVersion covers the tables below and what load puts in them. A file
	// of another version is thrown away and rebuilt.
	indexVersion = "6"
	pollInterval = 3 * time.Second
	// A full comparison finds rows that changed without an event, such as
	// progress removed by retention.
	compareInterval = 6 * time.Hour
	batchSize       = 100
	eventPage       = 2000
)

// Both indexed documents and the current-record matcher use indexText before
// SQLite tokenizes them. The ASCII tokenizer preserves those prepared words.
const ftsTokenizer = "tokenize='ascii'"

var indexSchema = []string{
	`CREATE TABLE state(key TEXT PRIMARY KEY,value TEXT NOT NULL)`,
	`CREATE TABLE sources(id INTEGER PRIMARY KEY,project TEXT NOT NULL,source TEXT NOT NULL,key TEXT NOT NULL,revision INTEGER NOT NULL,title_hash TEXT NOT NULL,UNIQUE(project,source,key))`,
	`CREATE TABLE docs(id INTEGER PRIMARY KEY,source_id INTEGER NOT NULL,project TEXT NOT NULL,kind TEXT NOT NULL,owner TEXT NOT NULL,part INTEGER NOT NULL CHECK(kind<>'job' OR part=0))`,
	`CREATE INDEX docs_source ON docs(source_id)`,
	`CREATE UNIQUE INDEX docs_singleton ON docs(project,kind,owner,part) WHERE kind IN ('note','finding')`,
	`CREATE TABLE project_indexes(project TEXT PRIMARY KEY,has_words INTEGER NOT NULL CHECK(has_words IN (0,1)))`,
}

// A project ID is never interpolated into SQL. Only a fixed prefix and its
// full SHA-256 hex digest form the identifier shared by the reader and writer.
func projectWords(project string) string {
	sum := sha256.Sum256([]byte(project))
	return "words_" + hex.EncodeToString(sum[:])
}

func projectHasWords(ctx context.Context, q querier, project string) (bool, error) {
	var has bool
	err := q.QueryRowContext(ctx, `SELECT has_words FROM project_indexes WHERE project=?`, project).Scan(&has)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return has, err
}

func ensureProjectWords(ctx context.Context, tx *sql.Tx, project string) error {
	// Contentless: only word positions are stored, never the text.
	if _, err := tx.ExecContext(ctx, `CREATE VIRTUAL TABLE `+projectWords(project)+` USING fts5(title,body,ids,content='',contentless_delete=1,`+ftsTokenizer+`,prefix='2 3')`); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO project_indexes VALUES(?,1) ON CONFLICT(project) DO UPDATE SET has_words=1`, project)
	return err
}

// Index owns the side file. It never writes to the main database.
type Index struct {
	store *core.Store
	path  string

	mu             sync.RWMutex // guards reader against close
	rankGeneration string       // changes on every opened side-file generation
	reader         *sql.DB
	writer         *sql.DB
	built          atomic.Bool
	startupPending atomic.Bool // this opened generation has not completed its first comparison
	readerDamaged  atomic.Bool
	slots          chan struct{}
	limit          time.Duration // for one index query; tests on a slow machine raise it
}

// New prepares an index stored under dir. Run opens and fills it.
func New(store *core.Store, dir string) *Index {
	return &Index{store: store, path: filepath.Join(dir, "search-index", "words.sqlite"), slots: make(chan struct{}, 2), limit: queryTimeout}
}

// Run keeps the index current until ctx ends. A failure only leaves search
// behind or unavailable; it never stops the service.
func (x *Index) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer x.close()
		var mark core.ChangeMark
		var compared time.Time
		for wait := time.Duration(0); ; wait = pollInterval {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			err := x.step(ctx, &mark, &compared)
			if err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "search_index_failed", "error", err)
				// Start again from a full comparison, on a new file if the
				// old one is damaged.
				compared = time.Time{}
				x.close()
				if damaged(err) {
					if removeErr := x.remove(); removeErr != nil {
						slog.WarnContext(ctx, "search_index_disposal_failed")
					}
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
				}
			}
		}
	}()
	return done
}

func (x *Index) step(ctx context.Context, mark *core.ChangeMark, compared *time.Time) error {
	// A reader can discover damage while the writer and main database are
	// idle. Closing under the write lock drains that generation's readers
	// before clearing their signal; no reader can flag a replacement file.
	if x.readerDamaged.Load() {
		x.close()
		*compared = time.Time{}
		if err := x.remove(); err != nil {
			return err
		}
		x.readerDamaged.Store(false)
	}

	if x.writer == nil {
		if err := x.open(ctx); err != nil {
			return err
		}
	}
	// Taken before the read, so a commit during it shows as a new mark.
	next, err := x.store.ChangeMark(ctx)
	if err != nil {
		return err
	}
	if time.Since(*compared) >= compareInterval {
		if err = x.compare(ctx); err != nil {
			return err
		}
		*compared = time.Now()
	} else if next != *mark {
		if err = x.follow(ctx); err != nil {
			return err
		}
	}
	*mark = next
	return nil
}

func (x *Index) open(ctx context.Context) error {
	if err := os.MkdirAll(filepath.Dir(x.path), 0700); err != nil {
		return err
	}
	if err := core.CheckPrivateDataDirectory(filepath.Dir(x.path)); err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		reader, writer, err := openIndexFile(ctx, x.path, x.store.InstanceID())
		if err == nil {
			built, err := readState(ctx, writer, "built")
			if err != nil {
				return errors.Join(err, reader.Close(), writer.Close())
			}
			x.mu.Lock()
			x.built.Store(built == "1")
			x.startupPending.Store(true)
			x.rankGeneration = core.NewID("rank")
			x.writer = writer
			x.reader = reader
			x.mu.Unlock()
			return nil
		}
		if attempt > 0 || ctx.Err() != nil || (!errors.Is(err, errOtherIndex) && !damaged(err)) {
			return err
		}
		if removeErr := x.remove(); removeErr != nil {
			return errors.Join(err, removeErr)
		}
	}
}

// Refuse unexpected inodes or shared permissions before opening or disposal.
// The owner-restricted index directory is the trust boundary.
func checkIndexFiles(path string) error {
	if err := core.CheckPrivateDataDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Lstat(path + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			return errors.New("unsafe search index file")
		}
	}
	return nil
}

func (x *Index) remove() error {
	if err := checkIndexFiles(x.path); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(x.path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (x *Index) close() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.built.Store(false)
	x.startupPending.Store(false)
	if x.reader != nil {
		_ = x.reader.Close()
		x.reader = nil
	}
	if x.writer != nil {
		_ = x.writer.Close()
		x.writer = nil
	}
}

func damaged(err error) bool {
	var coded interface{ Code() int }
	// SQLITE_CORRUPT and SQLITE_NOTADB.
	return errors.As(err, &coded) && (coded.Code()&255 == 11 || coded.Code()&255 == 26)
}

var errOtherIndex = errors.New("the search index belongs to another version or instance")

func openIndexFile(ctx context.Context, path, instance string) (_, _ *sql.DB, err error) {
	// Both the checked/created inode and SQLite's file URI must name the
	// same location, including when the daemon uses a relative data-dir.
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	if err = checkIndexFiles(path); err != nil {
		return nil, nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		err = f.Close()
	} else if errors.Is(err, os.ErrExist) {
		err = checkIndexFiles(path)
	}
	if err != nil {
		return nil, nil, err
	}
	slash := filepath.ToSlash(path)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	address := url.URL{Scheme: "file", Path: slash, RawQuery: url.Values{"_pragma": {"journal_mode(WAL)", "synchronous(NORMAL)", "busy_timeout(1000)"}}.Encode()}
	writer, err := sql.Open("sqlite", address.String())
	if err != nil {
		return nil, nil, err
	}
	writer.SetMaxOpenConns(1)
	defer func() {
		if err != nil {
			_ = writer.Close()
		}
	}()
	var tables int
	if err = writer.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema`).Scan(&tables); err != nil {
		return nil, nil, err
	}
	want := indexVersion + ":" + instance
	if tables == 0 {
		tx, err := writer.BeginTx(ctx, nil)
		if err != nil {
			return nil, nil, err
		}
		defer tx.Rollback()
		for _, statement := range indexSchema {
			if _, err = tx.ExecContext(ctx, statement); err != nil {
				return nil, nil, err
			}
		}
		if err = writeState(ctx, tx, "identity", want); err != nil {
			return nil, nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, nil, err
		}
	}
	got, err := readState(ctx, writer, "identity")
	if err != nil {
		return nil, nil, err
	}
	if got != want {
		return nil, nil, errOtherIndex
	}
	reader, err := sql.Open("sqlite", address.String())
	if err != nil {
		return nil, nil, err
	}
	reader.SetMaxOpenConns(2)
	reader.SetMaxIdleConns(2)
	return reader, writer, nil
}

type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readState(ctx context.Context, q querier, key string) (value string, err error) {
	err = q.QueryRowContext(ctx, `SELECT value FROM state WHERE key=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func writeState(ctx context.Context, tx *sql.Tx, key, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO state VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// ref names one stored record the index follows.
type ref struct{ project, source, key string }

// sourceVersion identifies the text indexed for a source. Progress itself is
// immutable, but repeats the job's current title. Hash that title rather than
// storing its text in the side file.
type sourceVersion struct {
	revision  int64
	titleHash string
}

func progressVersion(title string) sourceVersion {
	sum := sha256.Sum256([]byte(title))
	return sourceVersion{revision: 1, titleHash: hex.EncodeToString(sum[:])}
}

// Import events identify only their own project's new job mappings. The
// project-prefixed primary key scopes the lookup, without reading item_json.
const importedJobRefsSQL = `SELECT project_id,job_id,0 FROM coordination_import_records WHERE project_id=? AND import_revision=?`

// A snapshot can start, replace or end a run's current membership.
const observedRunRefsSQL = `SELECT project_id,id,0 FROM review_run_memberships INDEXED BY review_run_memberships_snapshot_start WHERE project_id=? AND start_revision=?
UNION ALL SELECT project_id,id,0 FROM review_run_memberships INDEXED BY review_run_memberships_snapshot_end WHERE project_id=? AND end_revision=?`

const (
	sourceJob      = "job"
	sourceProgress = "progress"
	sourceNote     = "note"
	sourceRun      = "run"
)

// compare makes the index match every current record, then follows events
// from the point the comparison was read at.
func (x *Index) compare(ctx context.Context) error {
	current := map[ref]sourceVersion{}
	var cursor int64
	if err := x.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(sequence),0) FROM events`).Scan(&cursor); err != nil {
			return err
		}
		for _, source := range []struct{ name, query string }{
			{sourceJob, `SELECT project_id,id,revision FROM jobs`},
			{sourceProgress, `SELECT p.project_id,p.sequence,j.title FROM job_progress_history p JOIN jobs j ON j.project_id=p.project_id AND j.id=p.job_id`},
			{sourceNote, `SELECT project_id,id,revision FROM notes`},
			{sourceRun, `SELECT c.project_id,c.id,m.version_revision FROM review_current_runs c JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision`},
		} {
			if err := readRefs(ctx, tx, source.name, current, source.query); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	rows, err := x.writer.QueryContext(ctx, `SELECT project,source,key,revision,title_hash FROM sources`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var changed []ref
	for rows.Next() {
		var r ref
		var version sourceVersion
		if err = rows.Scan(&r.project, &r.source, &r.key, &version.revision, &version.titleHash); err != nil {
			return err
		}
		if now, ok := current[r]; !ok || now != version {
			changed = append(changed, r)
		}
		if now, ok := current[r]; ok && now == version {
			delete(current, r)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	_ = rows.Close()
	seen := make(map[ref]bool, len(changed))
	for _, r := range changed {
		seen[r] = true
	}
	for r := range current {
		if !seen[r] {
			changed = append(changed, r)
		}
	}
	if err = x.update(ctx, changed); err != nil {
		return err
	}
	if err = x.pruneProjects(ctx); err != nil {
		return err
	}
	if err = x.setState(ctx, map[string]string{"cursor": strconv.FormatInt(cursor, 10), "built": "1"}); err != nil {
		return err
	}
	x.built.Store(true)
	x.startupPending.Store(false)
	return nil
}

// Actual deletion removes project events as well. Archive retains the project.
// Check the authoritative project inventory, independent of event cursors.
func (x *Index) pruneProjects(ctx context.Context) error {
	current := map[string]bool{}
	if err := x.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM projects`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var project string
			if err := rows.Scan(&project); err != nil {
				return err
			}
			current[project] = true
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return x.write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT project,has_words FROM project_indexes`)
		if err != nil {
			return err
		}
		defer rows.Close()
		gone := map[string]bool{}
		for rows.Next() {
			var project string
			var has bool
			if err := rows.Scan(&project, &has); err != nil {
				return err
			}
			if !current[project] {
				gone[project] = has
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for project, has := range gone {
			if _, err := tx.ExecContext(ctx, `DELETE FROM state WHERE key=?`, rankRevisionKey(project)); err != nil {
				return err
			}
			if has {
				if _, err := tx.ExecContext(ctx, `DROP TABLE `+projectWords(project)); err != nil {
					return err
				}
			}
			for _, statement := range []string{`DELETE FROM docs WHERE source_id IN (SELECT id FROM sources WHERE project=?)`, `DELETE FROM sources WHERE project=?`, `DELETE FROM project_indexes WHERE project=?`} {
				if _, err := tx.ExecContext(ctx, statement, project); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// follow applies the records named by events since the last pass.
func (x *Index) follow(ctx context.Context) error {
	stored, err := readState(ctx, x.writer, "cursor")
	if err != nil {
		return err
	}
	cursor, err := strconv.ParseInt(stored, 10, 64)
	if err != nil {
		return errOtherIndex
	}
	for more := true; more; {
		changed := map[ref]sourceVersion{}
		started := cursor
		if err = x.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
			type event struct {
				project, kind, resource string
				revision                int64
			}
			var events []event
			rows, err := tx.QueryContext(ctx, `SELECT sequence,project_id,event_type,resource_id,revision FROM events WHERE sequence>? ORDER BY sequence LIMIT ?`, cursor, eventPage)
			if err != nil {
				return err
			}
			defer rows.Close()
			read := 0
			for rows.Next() {
				var e event
				if err = rows.Scan(&cursor, &e.project, &e.kind, &e.resource, &e.revision); err != nil {
					return err
				}
				read++
				if strings.HasPrefix(e.kind, "job.") || strings.HasPrefix(e.kind, "note.") || e.kind == "review.observed" || e.kind == core.CoordinationImportedEvent {
					events = append(events, e)
				}
			}
			if err = rows.Err(); err != nil {
				return err
			}
			_ = rows.Close()
			more = read == eventPage
			for _, e := range events {
				switch {
				case strings.HasPrefix(e.kind, "note."):
					changed[ref{e.project, sourceNote, e.resource}] = sourceVersion{}
				case e.kind == "review.observed":
					// Refresh both opened and ended memberships, including removals.
					err = readRefs(ctx, tx, sourceRun, changed, observedRunRefsSQL, e.project, e.revision, e.project, e.revision)
				case e.kind == core.CoordinationImportedEvent:
					// Prepared imports write native jobs and progress without
					// individual job events. The event revision identifies the
					// exact batch in this project, not every historical import.
					imported := map[ref]sourceVersion{}
					if err = readRefs(ctx, tx, sourceJob, imported, importedJobRefsSQL, e.project, e.revision); err != nil {
						return err
					}
					for job := range imported {
						if err = readJobRefs(ctx, tx, changed, job); err != nil {
							return err
						}
					}
				default:
					err = readJobRefs(ctx, tx, changed, ref{e.project, sourceJob, e.resource})
				}
				if err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if cursor == started {
			return x.pruneProjects(ctx)
		}
		refs := make([]ref, 0, len(changed))
		for r, version := range changed {
			if r.source == sourceProgress {
				var indexed sourceVersion
				err = x.writer.QueryRowContext(ctx, `SELECT revision,title_hash FROM sources WHERE project=? AND source=? AND key=?`, r.project, r.source, r.key).Scan(&indexed.revision, &indexed.titleHash)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if err == nil && indexed == version {
					continue
				}
			}
			refs = append(refs, r)
		}
		if err = x.update(ctx, refs); err != nil {
			return err
		}
		if err = x.setState(ctx, map[string]string{"cursor": strconv.FormatInt(cursor, 10)}); err != nil {
			return err
		}
	}
	return x.pruneProjects(ctx)
}

// readJobRefs gathers a job and its retained progress once per event page.
// The project/job index bounds the progress read to this job.
func readJobRefs(ctx context.Context, tx *sql.Tx, into map[ref]sourceVersion, job ref) error {
	if _, done := into[job]; done {
		return nil
	}
	into[job] = sourceVersion{}
	return readRefs(ctx, tx, sourceProgress, into, `SELECT p.project_id,p.sequence,j.title FROM job_progress_history p JOIN jobs j ON j.project_id=p.project_id AND j.id=p.job_id WHERE p.project_id=? AND p.job_id=?`, job.project, job.key)
}

func readRefs(ctx context.Context, tx *sql.Tx, source string, into map[ref]sourceVersion, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		r := ref{source: source}
		var version sourceVersion
		if source == sourceProgress {
			var title string
			if err = rows.Scan(&r.project, &r.key, &title); err != nil {
				return err
			}
			version = progressVersion(title)
		} else if err = rows.Scan(&r.project, &r.key, &version.revision); err != nil {
			return err
		}
		into[r] = version
	}
	return rows.Err()
}

func (x *Index) setState(ctx context.Context, values map[string]string) error {
	return x.write(ctx, func(tx *sql.Tx) error {
		for key, value := range values {
			if err := writeState(ctx, tx, key, value); err != nil {
				return err
			}
		}
		return nil
	})
}

func (x *Index) write(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := x.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type doc struct {
	owner            string
	part             int64
	title, body, ids string
}

// update replaces the words of each record with its current text, or drops
// them when the record is gone. The database is read in short batches and is
// not held while the words are written.
func (x *Index) update(ctx context.Context, refs []ref) error {
	for len(refs) > 0 {
		batch := refs[:min(batchSize, len(refs))]
		refs = refs[len(batch):]
		type loaded struct {
			version sourceVersion
			docs    []doc
			found   bool
		}
		records := make([]loaded, len(batch))
		if err := x.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
			for i, r := range batch {
				if records[i].version, records[i].docs, err = load(ctx, tx, r); errors.Is(err, sql.ErrNoRows) {
					continue
				} else if err != nil {
					return err
				}
				records[i].found = true
			}
			return nil
		}); err != nil {
			return err
		}
		if err := x.write(ctx, func(tx *sql.Tx) error {
			projects := map[string]bool{}
			for i, r := range batch {
				if err := replaceTracked(ctx, tx, r, records[i].found, records[i].version, records[i].docs, projects); err != nil {
					return err
				}
			}
			return writeRankRevisions(ctx, tx, projects)
		}); err != nil {
			return err
		}
	}
	return nil
}

// The rank revision belongs to the same SQLite transaction as the indexed
// document changes. A follower checkpoint alone cannot invalidate a page.
func rankRevisionKey(project string) string { return "rank:" + projectWords(project) }

func writeRankRevisions(ctx context.Context, tx *sql.Tx, projects map[string]bool) error {
	for project := range projects {
		if err := writeState(ctx, tx, rankRevisionKey(project), core.NewID("rank")); err != nil {
			return err
		}
	}
	return nil
}

func replace(ctx context.Context, tx *sql.Tx, r ref, found bool, version sourceVersion, docs []doc) error {
	projects := map[string]bool{}
	if err := replaceTracked(ctx, tx, r, found, version, docs, projects); err != nil {
		return err
	}
	return writeRankRevisions(ctx, tx, projects)
}

func replaceTracked(ctx context.Context, tx *sql.Tx, r ref, found bool, version sourceVersion, docs []doc, projects map[string]bool) error {
	hasWords, err := projectHasWords(ctx, tx, r.project)
	if err != nil {
		return err
	}
	words := projectWords(r.project)
	var id int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM sources WHERE project=? AND source=? AND key=?`, r.project, r.source, r.key).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if found || err == nil {
		projects[r.project] = true
	}
	if err == nil {
		if hasWords {
			if _, err = tx.ExecContext(ctx, `DELETE FROM `+words+` WHERE rowid IN (SELECT id FROM docs WHERE source_id=?)`, id); err != nil {
				return err
			}
		}
		for _, statement := range []string{`DELETE FROM docs WHERE source_id=?`, `DELETE FROM sources WHERE id=?`} {
			if _, err = tx.ExecContext(ctx, statement, id); err != nil {
				return err
			}
		}
	}
	if !found {
		return nil
	}
	if !hasWords {
		if len(docs) > 0 {
			if err := ensureProjectWords(ctx, tx, r.project); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO project_indexes VALUES(?,0)`, r.project); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO sources(project,source,key,revision,title_hash) VALUES(?,?,?,?,?)`, r.project, r.source, r.key, version.revision, version.titleHash)
	if err != nil {
		return err
	}
	if id, err = result.LastInsertId(); err != nil {
		return err
	}
	kind := map[string]string{sourceJob: "job", sourceProgress: "job", sourceNote: "note", sourceRun: "finding"}[r.source]
	for _, d := range docs {
		if result, err = tx.ExecContext(ctx, `INSERT INTO docs(source_id,project,kind,owner,part) VALUES(?,?,?,?,?)`, id, r.project, kind, d.owner, d.part); err != nil {
			return err
		}
		row, err := result.LastInsertId()
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO `+words+`(rowid,title,body,ids) VALUES(?,?,?,?)`, row, indexText(d.title), indexText(d.body), indexText(d.ids)); err != nil {
			return err
		}
	}
	return nil
}
