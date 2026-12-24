package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Version five fences older binaries that assume one connector project binding.
// BaseSchemaVersion is the current base catalog shared with backup admission.
const BaseSchemaVersion = 8

const schemaVersion = BaseSchemaVersion

// OpenOption configures a store before it opens or creates any files.
type OpenOption func(*storeOptions) error

type storeOptions struct {
	transactionContext func(context.Context) context.Context

	schemaMigrationTimeout time.Duration
	foregroundWorkTimeout  time.Duration
}

// WithSchemaMigrationTimeout sets the budget for each exclusive startup domain
// migration, including its backfill. It does not change live write deadlines.
func WithSchemaMigrationTimeout(timeout time.Duration) OpenOption {
	return func(options *storeOptions) error {
		if err := ValidateSchemaMigrationTimeout(timeout); err != nil {
			return err
		}
		options.schemaMigrationTimeout = timeout
		return nil
	}
}

// WithTransactionContext installs a trusted decorator for repository callbacks.
func WithTransactionContext(decorate func(context.Context) context.Context) OpenOption {
	return func(options *storeOptions) error {
		options.transactionContext = decorate
		return nil
	}
}

type Store struct {
	transactionContext        func(context.Context) context.Context
	db                        *sql.DB
	writer                    *sql.DB
	admission                 chan struct{}
	instanceID                string
	signingKey                []byte
	eventMu                   sync.Mutex
	eventGroups               map[messageTopic]map[*messageWaiter]struct{}
	eventCount                int
	principalWaiters          map[string]int
	connectorEventCount       int
	connectorPrincipalWaiters map[string]int
	workerContact             workerContactState
	readerPool                readerPoolReport
	changes                   changeWatch
	assignmentProofs          assignmentExpiryProofCache
	inboxSuffixProofs         inboxSuffixExpiryProofCache

	schemaMigrationTimeout time.Duration
	foregroundWorkTimeout  time.Duration
}

func (s *Store) callbackContext(ctx context.Context) context.Context {
	if s.transactionContext != nil {
		return s.transactionContext(ctx)
	}
	return ctx
}

func (s *Store) InstanceID() string { return s.instanceID }
func (s *Store) DB() *sql.DB        { return s.db }
func (s *Store) Close() error {
	s.closeWorkerContact()
	return errors.Join(s.changes.close(), s.db.Close(), s.writer.Close())
}

// CheckPrivateDataDirectory verifies an existing directory without creating or
// changing it. Startup uses this before opening an installed database for migration.
func CheckPrivateDataDirectory(dataDir string) error {
	if err := checkDataDirectoryPath(dataDir); err != nil {
		return err
	}
	info, err := os.Lstat(dataDir)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return Fail("configuration_invalid", "Use a private directory with access restricted to its owner.", 500)
	}
	return nil
}

func checkDataDirectoryPath(dataDir string) error {
	if strings.TrimSpace(dataDir) == "" {
		return Fail("configuration_invalid", "A private data directory is required.", 500)
	}
	return nil
}

func Open(ctx context.Context, dataDir string, options ...OpenOption) (*Store, error) {
	configuration := storeOptions{
		schemaMigrationTimeout: DefaultSchemaMigrationTimeout,
		foregroundWorkTimeout:  writeTimeout,
	}
	for _, option := range options {
		if option == nil {
			return nil, Fail("configuration_invalid", "A store open option is invalid.", 500)
		}
		if err := option(&configuration); err != nil {
			return nil, err
		}
	}
	if err := checkDataDirectoryPath(dataDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return nil, Fail("storage_unavailable", "The private data directory could not be created.", 500)
	}
	if err := CheckPrivateDataDirectory(dataDir); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "firecontroller.sqlite")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		err = f.Close()
	} else if errors.Is(err, os.ErrExist) {
		var info os.FileInfo
		info, err = os.Lstat(path)
		if err == nil && (!info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0)) {
			err = errors.New("unsafe database file")
		}
	}
	if err != nil {
		return nil, Fail("storage_unavailable", "The private database file is unavailable or unsafe.", 500)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, Fail("storage_unavailable", "The database location is invalid.", 500)
	}
	u := databaseURL(absolute)
	q := url.Values{"_pragma": {"foreign_keys(1)", "synchronous(FULL)", "busy_timeout(0)"}, "_txlock": {"immediate"}}
	u.RawQuery = q.Encode()
	writer, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, Fail("storage_unavailable", "The database could not be opened.", 500)
	}
	writer.SetMaxOpenConns(1)
	s := &Store{
		transactionContext:     configuration.transactionContext,
		writer:                 writer,
		admission:              make(chan struct{}, 1),
		workerContact:          newWorkerContactState(time.Now()),
		schemaMigrationTimeout: configuration.schemaMigrationTimeout,
		foregroundWorkTimeout:  configuration.foregroundWorkTimeout,
	}
	if err = s.initialize(ctx, dataDir); err != nil {
		_ = writer.Close()
		return nil, err
	}
	q.Del("_txlock")
	u.RawQuery = q.Encode()
	s.db, err = sql.Open("sqlite", u.String())
	if err != nil {
		_ = writer.Close()
		return nil, Fail("storage_unavailable", "The database could not be opened.", 500)
	}
	s.db.SetMaxOpenConns(ReaderPoolSize)
	// Keep warm connections: the default of two idle would reopen the rest.
	s.db.SetMaxIdleConns(ReaderPoolSize)
	s.changes.db, err = sql.Open("sqlite", u.String())
	if err != nil {
		_ = s.Close()
		return nil, storageError(err)
	}
	s.changes.db.SetMaxOpenConns(1)
	if err = s.db.PingContext(ctx); err != nil {
		_ = s.Close()
		return nil, storageError(err)
	}
	s.readerPool.observe(s.db, time.Now)
	if err = s.ensureWorkerDisplayOrder(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err = s.ensureEventAssignmentIndex(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err = s.ensureEventMessageSendIndex(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err = s.ensureEventReviewObservedIndex(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err = s.ensureEventJobReadyIndex(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// A Windows drive path needs a leading slash in a file URI. Without it,
// net/url serializes C:/... as the authority in file://C:/..., which SQLite
// rejects. Keep filename punctuation escaped as path data on every platform.
func databaseURL(absolute string) url.URL {
	path := filepath.ToSlash(absolute)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return url.URL{Scheme: "file", Path: path}
}

// Use the same catalog probe before pointer-map configuration and inside
// the exclusive bootstrap transaction. A nonzero application ID marks a file
// even if its catalog is empty. FireController does not set that marker.
func inspectBaseCatalog(ctx context.Context, conn *sql.Conn) (version int, fresh bool, err error) {
	if err = conn.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&version); err != nil || version != 0 {
		return version, false, err
	}
	var applicationID int64
	if err = conn.QueryRowContext(ctx, "PRAGMA main.application_id").Scan(&applicationID); err != nil || applicationID != 0 {
		return version, false, err
	}
	err = conn.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM main.sqlite_schema)").Scan(&fresh)
	return version, fresh, err
}

func (s *Store) initialize(ctx context.Context, dir string) (resultErr error) {
	conn, err := s.writer.Conn(ctx)
	if err != nil {
		return storageError(err)
	}
	defer conn.Close()
	// Configure pointer maps before the fresh database creates its first table.
	// The setting takes effect outside a transaction.
	probedVersion, fresh, err := inspectBaseCatalog(ctx, conn)
	if err != nil {
		return storageError(err)
	}
	if fresh {
		// An empty catalog can still have an allocated header. Do not
		// change that file's mode before an exclusive bootstrap can commit.
		var pages int
		if err = conn.QueryRowContext(ctx, "PRAGMA main.page_count").Scan(&pages); err != nil {
			return storageError(err)
		}
		if pages == 0 {
			if _, err = conn.ExecContext(ctx, "PRAGMA main.auto_vacuum=INCREMENTAL"); err != nil {
				return storageError(err)
			}
		}
	}
	if _, err = conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		return storageError(err)
	}
	committed := false
	defer func() {
		if !committed {
			_, rollbackErr := conn.ExecContext(context.Background(), "ROLLBACK")
			if rollbackErr != nil {
				// An unmanaged SQL transaction without confirmed rollback
				// must not be returned to the pool.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
			var timeout *retainedStartupTimeout
			if errors.As(resultErr, &timeout) {
				resultErr = timeout.afterRollback(rollbackErr)
			}
		}
	}()
	version, lockedFresh, err := inspectBaseCatalog(ctx, conn)
	if err != nil {
		return storageError(err)
	}
	if version != probedVersion || fresh != lockedFresh {
		return Fail("schema_unsupported", "The database catalog changed during startup; retry with exclusive access to the data directory.", 500)
	}
	if version != 0 && version != BaseSchemaVersion {
		return Fail("schema_unsupported", "The database uses an unsupported FireController base schema.", 500)
	}
	if version == 0 {
		// Bootstrap must not adopt an unrelated unversioned database.
		if !lockedFresh {
			return Fail("schema_unsupported", "The unversioned database is not a fresh FireController database.", 500)
		}
		var reclamation int
		if err = conn.QueryRowContext(ctx, "PRAGMA main.auto_vacuum").Scan(&reclamation); err != nil {
			return storageError(err)
		}
		if reclamation != 2 {
			return Fail("storage_unavailable", "SQLite could not enable incremental reclamation before bootstrap; use a pristine database file.", 500)
		}
		// Bootstrap only initializes a new database. An existing credential is
		// never rotated or replaced from the token file during startup.
		token, err := bootstrapToken(dir)
		if err != nil {
			return err
		}
		key := make([]byte, 32)
		if _, err = rand.Read(key); err != nil {
			return Fail("bootstrap_failed", "Secure randomness is unavailable.", 500)
		}
		for _, statement := range schema {
			if _, err = conn.ExecContext(ctx, statement); err != nil {
				return storageError(err)
			}
		}
		for _, statement := range ConnectorCredentialSchemaSQL() {
			if _, err = conn.ExecContext(ctx, statement); err != nil {
				return storageError(err)
			}
		}
		if _, err = conn.ExecContext(ctx, projectHandleTableDDL); err != nil {
			return storageError(err)
		}
		if _, err = conn.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES('instance_id',?),('signing_key',?),('schema:project_management','1'),('schema:worker_retirements','1'),('schema:project_handles','1')", NewID("instance"), hex.EncodeToString(key)); err != nil {
			return storageError(err)
		}
		if _, err = conn.ExecContext(ctx, "INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES(?,?,?,1,0)", NewID("credential"), NewID("principal"), tokenHash(token)); err != nil {
			return storageError(err)
		}
	}
	if version == BaseSchemaVersion {
		err = s.validateRetainedStartupDomain(ctx, conn, "administration", validateAdministrationSchema)
	} else {
		err = validateAdministrationSchema(ctx, conn)
	}
	if err != nil {
		return err
	}
	if version == BaseSchemaVersion {
		err = s.validateRetainedStartupDomain(ctx, conn, "project handle", validateProjectHandleLayout)
	} else {
		err = validateProjectHandleLayout(ctx, conn)
	}
	if err != nil {
		return err
	}
	var key string
	if err = conn.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='instance_id'").Scan(&s.instanceID); err != nil {
		return Fail("schema_invalid", "Required instance metadata is unavailable.", 500)
	}
	if err = conn.QueryRowContext(ctx, "SELECT value FROM metadata WHERE key='signing_key'").Scan(&key); err != nil {
		return Fail("schema_invalid", "Required signing metadata is unavailable.", 500)
	}
	s.signingKey, err = hex.DecodeString(key)
	if err != nil || len(s.signingKey) != 32 || s.instanceID == "" {
		return Fail("schema_invalid", "Required instance metadata is invalid.", 500)
	}
	if err = ValidateRetainedReceiptSchema(ctx, conn); err != nil {
		return err
	}
	if err = validateConnectorCredentialSchema(ctx, conn); err != nil {
		return err
	}
	if err = ValidateWorkerSchemaV6(ctx, conn); err != nil {
		return err
	}
	if version == 0 {
		if _, err = conn.ExecContext(ctx, "PRAGMA user_version="+strconv.Itoa(BaseSchemaVersion)); err != nil {
			return storageError(err)
		}
	}
	if err = commitBaseSchema(ctx, conn); err != nil {
		return err
	}
	committed = true
	return enableDurableWALAfterBaseCommit(ctx, conn)
}

func enableDurableWALAfterBaseCommit(ctx context.Context, conn *sql.Conn) error {
	if err := mutationDeadlineError(ctx, time.Now()); err != nil {
		return interruptedAfterBaseSchemaCommit(err)
	}
	var journal string
	err := conn.QueryRowContext(ctx, "PRAGMA journal_mode=WAL").Scan(&journal)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return interruptedAfterBaseSchemaCommit(err)
	}
	if err != nil || journal != "wal" {
		return Fail("storage_unavailable", "The database cannot enable durable WAL storage.", 500)
	}
	return nil
}

func interruptedAfterBaseSchemaCommit(err error) error {
	return &classifiedStorageOverload{
		Fail("overloaded", "The base database schema was committed, but startup was interrupted before durable WAL storage was confirmed. Retry startup.", 503),
		classifyStorageOverload(err),
	}
}

// schemaCommitRefusal preserves the authoritative budget result. A native
// SQLite hook veto rolls back the transaction as part of rejecting COMMIT;
// a refusal before SQLite starts leaves the exclusive transaction open.
type schemaCommitRefusal struct {
	error
	cause      error
	rolledBack bool
}

func (e *schemaCommitRefusal) Unwrap() error { return e.error }

// Commit with the caller's absolute budget checked at SQLite's commit
// decision. Once allowed, never turn a successful commit into a late
// cancellation, even if the driver returns after the budget expires.
func commitBaseSchema(ctx context.Context, conn *sql.Conn) error {
	if err := mutationDeadlineError(ctx, time.Now()); err != nil {
		return &schemaCommitRefusal{error: storageError(err), cause: err}
	}
	guard := mutationCommitGuard{ctx: ctx}
	if err := setMutationCommitHook(conn, guard.authorize); err != nil {
		return NormalizeStorageError(err)
	}
	defer setMutationCommitHook(conn, nil)
	if _, err := conn.ExecContext(context.WithoutCancel(ctx), "COMMIT"); err != nil {
		if guard.veto != nil {
			return &schemaCommitRefusal{error: storageError(guard.veto), cause: guard.veto, rolledBack: true}
		}
		return storageError(err)
	}
	return nil
}

// CommitSchemaTransaction checks the caller's budget at SQLite's commit
// decision. tx must belong to the pinned conn and neither may be used
// concurrently. A veto confirms rollback; other failures do not. A commit
// SQLite already authorized is not turned into a late cancellation.
func CommitSchemaTransaction(ctx context.Context, conn *sql.Conn, tx *sql.Tx) (rolledBack bool, err error) {
	if err := mutationDeadlineError(ctx, time.Now()); err != nil {
		return false, err
	}
	guard := mutationCommitGuard{ctx: ctx}
	if err := setMutationCommitHook(conn, guard.authorize); err != nil {
		return false, err
	}
	defer setMutationCommitHook(conn, nil)
	if err := tx.Commit(); err != nil {
		if guard.veto != nil {
			return true, guard.veto
		}
		return false, err
	}
	return false, nil
}

func bootstrapToken(dir string) (string, error) {
	path := filepath.Join(dir, "bootstrap-admin.token")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		info, e := os.Lstat(path)
		if e != nil || !info.Mode().IsRegular() || info.Size() > 256 || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			return "", Fail("bootstrap_failed", "The existing bootstrap credential file is unsafe.", 500)
		}
		data, e := os.ReadFile(path)
		token := strings.TrimSpace(string(data))
		// HTTP rejects controls other than HTAB in header values, and
		// validBearerToken already excludes tabs and framing whitespace.
		if e != nil || len(token) < 32 || !validBearerToken(token) || strings.IndexFunc(token, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return "", Fail("bootstrap_failed", "The existing bootstrap credential file is invalid.", 500)
		}
		return token, nil
	}
	if err != nil {
		return "", Fail("bootstrap_failed", "The bootstrap credential file could not be created.", 500)
	}
	defer f.Close()
	token := NewID("fc_admin")
	if _, err = f.WriteString(token + "\n"); err != nil {
		return "", Fail("bootstrap_failed", "The bootstrap credential could not be saved.", 500)
	}
	if err = f.Sync(); err != nil {
		return "", Fail("bootstrap_failed", "The bootstrap credential could not be saved durably.", 500)
	}
	return token, nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NormalizeStorageError classifies an operational storage failure without
// replacing an already classified domain error or exposing driver diagnostics.
func NormalizeStorageError(err error) error {
	if err == nil {
		return nil
	}
	var failure *Error
	if errors.As(err, &failure) {
		return err
	}
	return storageError(err)
}

func storageError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &classifiedStorageOverload{Fail("overloaded", "The operation deadline or cancellation prevented completion.", 503), classifyStorageOverload(err)}
	}
	// Driver codes are inspected without returning SQL or private values.
	var coded interface{ Code() int }
	if errors.As(err, &coded) && (coded.Code()&255 == 5 || coded.Code()&255 == 6) {
		return &classifiedStorageOverload{Fail("overloaded", "Storage is busy; retry the same mutation key later.", 503), "sqlite_busy"}
	}
	return Fail("storage_unavailable", "The storage operation could not be completed.", 500)
}

const writeTimeout = 2 * time.Second

// ProjectArchivesTableDDL is the current bootstrap table definition used by
// backup inventory to validate the catalog without restricting lookup indexes.
const ProjectArchivesTableDDL = `CREATE TABLE project_archives(project_id TEXT PRIMARY KEY REFERENCES projects(id),archived_at TEXT NOT NULL,actor_id TEXT NOT NULL)`

var schema = []string{
	`CREATE TABLE metadata(key TEXT PRIMARY KEY,value TEXT NOT NULL)`,
	`CREATE TABLE projects(id TEXT PRIMARY KEY,name TEXT NOT NULL,github_repository_id INTEGER NOT NULL UNIQUE CHECK(github_repository_id>0),repository TEXT NOT NULL)`,
	ProjectArchivesTableDDL,
	`CREATE TABLE credential_labels(credential_id TEXT PRIMARY KEY REFERENCES credentials(id),label TEXT NOT NULL CHECK(length(label) BETWEEN 1 AND 80),updated_at TEXT NOT NULL,actor_id TEXT NOT NULL)`,
	`CREATE TABLE project_watched_branches(project_id TEXT PRIMARY KEY REFERENCES projects(id),branches_json TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>=1),actor_id TEXT NOT NULL,updated_at TEXT NOT NULL)`,
	workersV6Table,
	workersV6NameIndex,
	`CREATE TABLE credentials(id TEXT PRIMARY KEY,principal_id TEXT NOT NULL UNIQUE,token_sha256 TEXT NOT NULL UNIQUE,is_admin INTEGER NOT NULL CHECK(is_admin IN(0,1)),revoked INTEGER NOT NULL CHECK(revoked IN(0,1)))`,
	projectManageGrantsTableV1,
	workerRetirementsV1Table,
	receiptCurrentTable,
	`CREATE TABLE events(sequence INTEGER PRIMARY KEY AUTOINCREMENT,project_id TEXT NOT NULL REFERENCES projects(id),event_type TEXT NOT NULL,resource_id TEXT NOT NULL,revision INTEGER NOT NULL,actor_id TEXT NOT NULL,payload_json TEXT NOT NULL,created_at TEXT NOT NULL)`,
	`CREATE INDEX events_project_sequence ON events(project_id,sequence)`,
}
