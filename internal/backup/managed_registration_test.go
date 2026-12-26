package backup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestManagedRegistrationSettlesAfterCreationCancellation(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m.wait = func(context.Context, time.Duration) error { return nil }
	create := m.create
	var published createdBundle
	m.create = func(ctx context.Context, s *core.Store, source, destination string) (createdBundle, error) {
		result, err := create(ctx, s, source, destination)
		if err == nil {
			published = result
			cancel()
		}
		return result, err
	}
	var reports []error
	if err := m.Run(ctx, func(err error) { reports = append(reports, err) }); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 1 {
		t.Fatal("cancelled retention outcome", reports)
	}
	backupCode(t, reports[0], "backup_retention_failed")
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil || status.LastSuccess == nil || *status.LastSuccess != published.Summary || status.LastAttempt == nil || status.LastAttempt.State != "complete" || publicationCount(t, f.store) != 0 {
		t.Fatal("published backup lost registration after cancellation", status, err)
	}
	var state, hash string
	if err := f.store.DB().QueryRow(`SELECT state,manifest_sha256 FROM managed_backup_bundles WHERE id=?`, published.ID).Scan(&state, &hash); err != nil || state != "retained" || hash != published.hash {
		t.Fatal("cancelled creation did not settle exact ownership", state, hash, err)
	}
	if _, err := Inspect(t.Context(), published.Path); err != nil {
		t.Fatal("registered publication is not usable", err)
	}
}

// Install the temporary fixture trigger on Store's actual writer connection.
// It aborts ownership insertion without touching publication or source schema.
func managedRegistrationRejectInserts(t *testing.T, m *Manager) func() {
	t.Helper()
	if err := m.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `CREATE TEMP TRIGGER reject_managed_registration BEFORE INSERT ON main.managed_backup_bundles BEGIN SELECT RAISE(ABORT,'fixture registration rollback'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := m.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS temp.reject_managed_registration`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func publicationCount(t *testing.T, s *core.Store) int {
	t.Helper()
	var count int
	if err := s.DB().QueryRow(`SELECT count(*) FROM managed_backup_publications`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func bundleState(t *testing.T, s *core.Store, id string) string {
	t.Helper()
	var state string
	if err := s.DB().QueryRow(`SELECT state FROM managed_backup_bundles WHERE id=?`, id).Scan(&state); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
	return state
}

// failRegistration publishes one real bundle whose ownership write is refused.
func failRegistration(t *testing.T, m *Manager) createdBundle {
	t.Helper()
	create := m.create
	var published createdBundle
	var removeTrigger func()
	m.create = func(ctx context.Context, s *core.Store, source, destination string) (createdBundle, error) {
		result, err := create(ctx, s, source, destination)
		if err == nil {
			published = result
			removeTrigger = managedRegistrationRejectInserts(t, m)
		}
		return result, err
	}
	err := m.attempt(t.Context())
	m.create = create
	if removeTrigger == nil {
		t.Fatal("fixture published nothing", err)
	}
	removeTrigger()
	if err == nil {
		t.Fatal("refused registration was not reported")
	}
	return published
}

func TestManagedUnregisteredBundleIsRegisteredByTheNextAttempt(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	published := failRegistration(t, m)
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil || status.State != "scheduled" || status.NextAttemptAt == "" || status.LastSuccess != nil || status.LastAttempt == nil || status.LastAttempt.Reason != "backup_registration_failed" {
		t.Fatal("failed registration was hidden or stopped the schedule", status, err)
	}
	if bundleState(t, f.store, published.ID) != "" || publicationCount(t, f.store) != 1 {
		t.Fatal("fixture did not leave an unfinished publication")
	}
	files := restoreTree(t, published.Path)
	restarted, err := NewManager(f.store, f.dir, m.config)
	if err != nil {
		t.Fatal(err)
	}
	// The earlier bundle must be settled even when the next copy itself fails.
	create := restarted.create
	restarted.create = func(context.Context, *core.Store, string, string) (createdBundle, error) {
		return createdBundle{}, unavailable()
	}
	if err := restarted.attempt(t.Context()); err == nil {
		t.Fatal("fixture creation failure disappeared")
	}
	status, err = ReadStatus(t.Context(), f.dir)
	if err != nil || status.LastSuccess == nil || *status.LastSuccess != published.Summary {
		t.Fatal("completed bundle did not become a backup", status, err)
	}
	if bundleState(t, f.store, published.ID) != "retained" || publicationCount(t, f.store) != 0 || !reflect.DeepEqual(files, restoreTree(t, published.Path)) {
		t.Fatal("settling changed the bundle or left its record")
	}
	restarted.create = create
	if err := restarted.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(m.config.Destination); err != nil || len(entries) != 2 {
		t.Fatal("later attempt lost or duplicated a bundle", entries, err)
	}
}

func TestManagedInterruptedStagingIsDiscardedByTheNextAttempt(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	create := m.create
	stopped := new(int)
	var stage string
	// A panic after staging stands in for a killed daemon: no cleanup runs.
	m.create = func(ctx context.Context, s *core.Store, source, destination string) (createdBundle, error) {
		result, err := create(ctx, s, source, destination)
		if err != nil {
			t.Fatal(err)
		}
		stage = bundleStagingPath(destination, result.ID)
		if err := os.Rename(result.Path, stage); err != nil {
			t.Fatal(err)
		}
		panic(stopped)
	}
	func() {
		defer func() {
			if recover() != stopped {
				t.Fatal("fixture did not stop during staging")
			}
		}()
		_ = m.attempt(t.Context())
	}()
	restarted, err := NewManager(f.store, f.dir, m.config)
	if err != nil {
		t.Fatal(err)
	}
	if restarted.next.After(time.Now()) {
		t.Fatal("interrupted backup was not due at once", restarted.next)
	}
	if err := restarted.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(m.config.Destination)
	if err != nil || len(entries) != 1 || filepath.Join(m.config.Destination, entries[0].Name()) == stage || publicationCount(t, f.store) != 0 {
		t.Fatal("abandoned staging survived", entries, err)
	}
}

func TestManagedReplacedPublicationIsNeitherAdoptedNorDeleted(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	published := failRegistration(t, m)
	original := restoreTree(t, published.Path)
	parked := published.Path + ".preserved"
	if err := os.Rename(published.Path, parked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(published.Path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(published.Path, "foreign-note"), []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	backupCode(t, m.attempt(t.Context()), "backup_registration_failed")
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil || status.LastSuccess != nil || bundleState(t, f.store, published.ID) != "" || publicationCount(t, f.store) != 0 {
		t.Fatal("replacement was adopted or not settled", status, err)
	}
	// It is reported once; it does not stop later backups.
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, restoreTree(t, parked)) || !reflect.DeepEqual(map[string]string{"foreign-note": "preserve"}, restoreTree(t, published.Path)) {
		t.Fatal("settling changed the original or the foreign directory")
	}
}

func TestManagedUnfinishedPublicationElsewhereDoesNotStopNewDestination(t *testing.T) {
	for _, gone := range []bool{false, true} {
		f, m := newManagedFixture(t, 1)
		published := failRegistration(t, m)
		if gone {
			if err := os.WriteFile(filepath.Join(published.Path, "manifest.json"), []byte("tampered"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cfg := m.config
		cfg.Destination = filepath.Join(t.TempDir(), "replacement-destination")
		replacement, err := NewManager(f.store, f.dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := replacement.attempt(t.Context()); err != nil {
			t.Fatal("old destination stopped a new one", err)
		}
		status, err := ReadStatus(t.Context(), f.dir)
		if err != nil || status.LastSuccess == nil || filepath.Dir(status.LastSuccess.Path) != cfg.Destination {
			t.Fatal(status, err)
		}
		want := "retained"
		if gone {
			want = ""
		}
		if got := bundleState(t, f.store, published.ID); got != want {
			t.Fatal("old bundle settled wrongly", got, want)
		}
	}
}

func TestManagedRestoredCopyLeavesPredecessorPublicationAlone(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	published := failRegistration(t, m)
	files := restoreTree(t, published.Path)
	manual, err := Create(t.Context(), f.store, f.dir, filepath.Join(t.TempDir(), "recovery-bundle"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "inactive-copy")
	restored, err := Restore(t.Context(), manual.Path, dir)
	if err != nil {
		t.Fatal(err)
	}
	_, tokenFile := generationToken(t)
	if _, err := Activate(t.Context(), dir, ActivationRequest{ExpectedInstanceID: restored.InstanceID, FencedPredecessorID: restored.SourceInstanceID, AdminTokenFile: tokenFile}); err != nil {
		t.Fatal(err)
	}
	s := activationOpen(t, dir)
	current, err := NewManager(s, dir, m.config)
	if err != nil {
		t.Fatal(err)
	}
	if err := current.attempt(t.Context()); err != nil {
		t.Fatal("restored copy could not create its own backup", err)
	}
	if bundleState(t, s, published.ID) != "" || !reflect.DeepEqual(files, restoreTree(t, published.Path)) {
		t.Fatal("restored copy adopted or changed its predecessor's bundle")
	}
}

func TestManagedRegistrationRecoversOnlyExactCommittedOwnership(t *testing.T) {
	for _, change := range []string{"exact", "hash", "destination", "source", "state", "success"} {
		t.Run(change, func(t *testing.T) {
			f, m := newManagedFixture(t, 1)
			published, err := createManaged(t.Context(), f.store, core.NewID("backup"), f.dir, m.config.Destination, nil)
			if err != nil {
				t.Fatal(err)
			}
			started := managedStamp(time.Now())
			if err := m.registerCreated(t.Context(), published, started); err != nil {
				t.Fatal("initial actual registration", err)
			}
			switch change {
			case "hash", "destination", "source", "state":
				column, value := "manifest_sha256", strings.Repeat("a", 64)
				switch change {
				case "destination":
					column, value = "destination", filepath.Join(t.TempDir(), "other")
				case "source":
					column, value = "source_instance_id", "instance_"+strings.Repeat("a", 32)
				case "state":
					column, value = "state", "cleanup_failed"
				}
				if _, err := f.store.DB().Exec(`UPDATE managed_backup_bundles SET `+column+`=? WHERE id=?`, value, published.ID); err != nil {
					t.Fatal(err)
				}
			case "success":
				if err := m.update(t.Context(), func(r *managedRecord, _ *sql.Tx) error {
					changed := *r.Status.LastSuccess
					changed.DatabaseBytes++
					r.Status.LastSuccess = &changed
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			rows := backupRows(t, f.store.DB())
			files := restoreTree(t, published.Path)
			err = m.registerCreated(t.Context(), published, started)
			if (err == nil) != (change == "exact") {
				t.Fatal("ownership recovery ignored exact retained identity", change, err)
			}
			if !reflect.DeepEqual(rows, backupRows(t, f.store.DB())) || !reflect.DeepEqual(files, restoreTree(t, published.Path)) {
				t.Fatal("duplicate/rejected registration rewrote retained evidence")
			}
		})
	}
}

func TestManagedRetryRechecksKeeperAfterInterruptedRetention(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	older := retainedIntegrityBundles(t, m)[0]
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	create := m.create
	m.create = func(ctx context.Context, s *core.Store, source, destination string) (createdBundle, error) {
		result, err := create(ctx, s, source, destination)
		cancel() // Registration can finish, but the keeper check cannot start.
		return result, err
	}
	backupCode(t, m.attempt(ctx), "backup_retention_failed")
	newest := retainedIntegrityBundles(t, m)[0]
	if newest.id == older.id {
		t.Fatal("no new keeper")
	}
	// The directory and manifest are unchanged, but the database was
	// damaged between attempts. The older copy is now the only good one.
	if err := os.Truncate(filepath.Join(newest.destination, newest.id, "firecontroller.sqlite"), 1); err != nil {
		t.Fatal(err)
	}
	if err := m.retain(t.Context()); !errors.Is(err, errManagedRetentionKeeperDropped) {
		t.Fatalf("stale keeper proof reused on retry, fallback state %s, error %v", retentionBundleState(t, m, older), err)
	}
	if _, err := Inspect(t.Context(), filepath.Join(older.destination, older.id)); err != nil {
		t.Fatal("lost the last usable backup", err)
	}
}
