package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func retentionCancellationFixture(t *testing.T) (*Manager, ownedBundle, map[string]string) {
	t.Helper()
	f, m := newManagedFixture(t, 2)
	if reports := runManaged(t, m, 2); len(reports) != 0 {
		t.Fatal(reports)
	}
	var b ownedBundle
	if err := f.store.DB().QueryRow(`SELECT id,destination,source_instance_id,manifest_sha256,state FROM managed_backup_bundles ORDER BY sequence LIMIT 1`).Scan(&b.id, &b.destination, &b.instance, &b.hash, &b.state); err != nil {
		t.Fatal(err)
	}
	m.config.Keep = 1
	return m, b, restoreTree(t, filepath.Join(b.destination, b.id))
}
func retentionBundleState(t *testing.T, m *Manager, b ownedBundle) string {
	t.Helper()
	var state string
	if err := m.store.DB().QueryRow(`SELECT state FROM managed_backup_bundles WHERE id=?`, b.id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}
func TestManagedRetentionCancellationBeforeFirstUnlinkCanRetry(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "deadline"}[deadline], func(t *testing.T) {
			m, b, before := retentionCancellationFixture(t)
			original := m.remove
			m.remove = func(ctx context.Context, path string, manifest Manifest) error {
				if retentionBundleState(t, m, b) != "deleting" {
					t.Fatal("deletion was not admitted")
				}
				stopped, cancel := context.WithCancel(ctx)
				if deadline {
					cancel()
					stopped, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				}
				cancel()
				return removeManagedBundle(stopped, path, manifest)
			}
			if err := m.retain(t.Context()); err == nil {
				t.Fatal("cancellation not reported")
			}
			if state := retentionBundleState(t, m, b); state != "retained" {
				t.Fatalf("untouched bundle permanently poisoned: %s", state)
			}
			if !reflect.DeepEqual(before, restoreTree(t, filepath.Join(b.destination, b.id))) {
				t.Fatal("initial cancellation changed files")
			}
			m.remove = original
			if err := m.retain(t.Context()); err != nil {
				t.Fatal("next maintenance could not retry", err)
			}
			if state := retentionBundleState(t, m, b); state != "deleted" {
				t.Fatal(state)
			}
		})
	}
}
func TestManagedRetentionCancelledOpaqueRemovalStillHolds(t *testing.T) {
	for _, sameCode := range []bool{false, true} {
		for _, partial := range []bool{false, true} {
			t.Run(map[bool]string{false: "opaque error", true: "partial unlink"}[partial]+map[bool]string{false: "/raw", true: "/same public code"}[sameCode], func(t *testing.T) {
				m, b, before := retentionCancellationFixture(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				m.remove = func(_ context.Context, path string, _ Manifest) error {
					if partial {
						if err := os.Remove(filepath.Join(path, "manifest.sha256")); err != nil {
							t.Fatal(err)
						}
					}
					cancel()
					if sameCode {
						return unavailable()
					}
					return errors.New("unclassified removal result")
				}
				if err := m.retain(ctx); err == nil {
					t.Fatal("removal failure not reported")
				}
				if state := retentionBundleState(t, m, b); state != "cleanup_failed" {
					t.Fatal("unknown removal was retried", state)
				}
				if !partial && !reflect.DeepEqual(before, restoreTree(t, filepath.Join(b.destination, b.id))) {
					t.Fatal("opaque failure changed files")
				}
				m.remove = func(context.Context, string, Manifest) error { t.Fatal("failed deletion retried"); return nil }
				if err := m.retain(t.Context()); err == nil {
					t.Fatal("cleanup hold missing")
				}
			})
		}
	}
}

// The context cancels at a real I/O/transaction boundary without sleeping or
// replacing verification/removal with a fake successful implementation.
type retentionBoundaryContext struct {
	context.Context
	cancel   context.CancelFunc
	boundary func() bool
}

func (c *retentionBoundaryContext) Err() error {
	if c.Context.Err() == nil && c.boundary() {
		c.cancel()
	}
	return c.Context.Err()
}
func TestManagedRetentionCancelledVerificationBoundaryDefersTamperJudgment(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		for _, tamper := range []bool{false, true} {
			t.Run(map[bool]string{false: "cancel", true: "deadline"}[deadline]+map[bool]string{false: "/valid retry", true: "/tamper next attempt"}[tamper], func(t *testing.T) {
				m, b, before := retentionCancellationFixture(t)
				rowsBefore := backupRows(t, m.store.DB())
				ctx, cancel := context.WithCancel(t.Context())
				if deadline {
					cancel()
					ctx, cancel = context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				}
				cancel()
				// Exercise the actual verification boundary with an already stopped
				// context; this does not inject cancellation partway through hashing.
				manifest, info, err := m.verifyOwnedBundle(ctx, b)
				if !errors.Is(err, errManagedVerificationInterrupted) || info != nil || !reflect.DeepEqual(manifest, Manifest{}) {
					t.Fatal("interrupted verification claimed validity", manifest, info, err)
				}
				path := filepath.Join(b.destination, b.id)
				if !reflect.DeepEqual(rowsBefore, backupRows(t, m.store.DB())) || !reflect.DeepEqual(before, restoreTree(t, path)) {
					t.Fatal("cancelled verification changed rows or files")
				}
				if tamper {
					if err := os.WriteFile(filepath.Join(path, "manifest.json"), []byte("tampered"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				err = m.retain(t.Context())
				if tamper {
					if err == nil || retentionBundleState(t, m, b) != "cleanup_failed" {
						t.Fatal("fresh verification ignored tamper", err)
					}
				} else if err != nil || retentionBundleState(t, m, b) != "deleted" {
					t.Fatal("untouched candidate not retryable", err)
				}
			})
		}
	}
}
func TestManagedRetentionCancellationAfterAdmissionBeforeRemoval(t *testing.T) {
	m, b, before := retentionCancellationFixture(t)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &retentionBoundaryContext{Context: base, cancel: cancel}
	ctx.boundary = func() bool { return retentionBundleState(t, m, b) == "deleting" }
	m.remove = func(context.Context, string, Manifest) error {
		t.Fatal("cancelled admission invoked removal")
		return nil
	}
	if err := m.retain(ctx); err == nil {
		t.Fatal("cancellation not reported")
	}
	if ctx.Err() == nil || retentionBundleState(t, m, b) != "retained" {
		t.Fatal("untouched admission not reverted")
	}
	if !reflect.DeepEqual(before, restoreTree(t, filepath.Join(b.destination, b.id))) {
		t.Fatal("cancelled admission changed files")
	}
	m.remove = removeManagedBundle
	if err := m.retain(t.Context()); err != nil {
		t.Fatal("next maintenance could not retry", err)
	}
}
func TestManagedRetentionInterruptedRemovalIsFinishedNextPass(t *testing.T) {
	// Each boundary stops after one more of the files removal takes in order.
	for _, gone := range []string{"manifest.sha256", "firecontroller.sqlite", "manifest.json"} {
		for _, addition := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/addition=%t", gone, addition), func(t *testing.T) {
				m, b, _ := retentionCancellationFixture(t)
				base, cancel := context.WithCancel(t.Context())
				defer cancel()
				ctx := &retentionBoundaryContext{Context: base, cancel: cancel}
				path := filepath.Join(b.destination, b.id)
				ctx.boundary = func() bool { _, err := os.Lstat(filepath.Join(path, gone)); return os.IsNotExist(err) }
				if err := m.retain(ctx); err == nil {
					t.Fatal("partial cancellation not reported")
				}
				if ctx.Err() == nil || retentionBundleState(t, m, b) != "deleting" {
					t.Fatal("interrupted removal lost its record")
				}
				if addition {
					if err := os.WriteFile(filepath.Join(path, "foreign-note"), []byte("preserve"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				before := restoreTree(t, path)
				// Startup must leave the recorded deletion for the next pass.
				restarted, err := NewManager(m.store, m.dataDir, m.config)
				if err != nil {
					t.Fatal(err)
				}
				err = restarted.retain(t.Context())
				if addition {
					if err == nil || retentionBundleState(t, m, b) != "cleanup_failed" || !reflect.DeepEqual(before, restoreTree(t, path)) {
						t.Fatal("unknown file was deleted or ignored", err)
					}
					return
				}
				if err != nil || retentionBundleState(t, m, b) != "deleted" {
					t.Fatal("interrupted removal was not finished", err)
				}
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("remnants survived", err)
				}
			})
		}
	}
}

func TestManagedRetentionInterruptedRemovalSettlesObservedState(t *testing.T) {
	for _, state := range []string{"untouched", "gone", "changed manifest", "destination gone"} {
		t.Run(state, func(t *testing.T) {
			m, b, _ := retentionCancellationFixture(t)
			m.config.Keep = 2
			path := filepath.Join(b.destination, b.id)
			if _, err := m.store.DB().Exec(`UPDATE managed_backup_bundles SET state='deleting' WHERE id=?`, b.id); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"untouched": "retained", "gone": "deleted", "changed manifest": "cleanup_failed", "destination gone": "deleting"}[state]
			var err error
			switch state {
			case "gone":
				err = os.RemoveAll(path)
			case "changed manifest":
				err = errors.Join(os.Remove(filepath.Join(path, "manifest.sha256")), os.WriteFile(filepath.Join(path, "manifest.json"), []byte("{}"), 0600))
			case "destination gone":
				err = os.Rename(b.destination, b.destination+".unmounted")
			}
			if err != nil {
				t.Fatal(err)
			}
			err = m.settleDeletions(t.Context())
			if got := retentionBundleState(t, m, b); got != want || (err == nil) != (want == "retained" || want == "deleted") {
				t.Fatal("settled wrongly", got, want, err)
			}
		})
	}
}

func TestManagedRetentionUntouchedSettlementRequiresExactLedgerIdentity(t *testing.T) {
	m, b, before := retentionCancellationFixture(t)
	m.remove = func(ctx context.Context, path string, manifest Manifest) error {
		if _, err := m.store.DB().Exec(`UPDATE managed_backup_bundles SET manifest_sha256=? WHERE id=?`, strings.Repeat("a", 64), b.id); err != nil {
			t.Fatal(err)
		}
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		return removeManagedBundle(stopped, path, manifest)
	}
	if err := m.retain(t.Context()); err == nil {
		t.Fatal("changed ledger identity was silently reset")
	}
	if retentionBundleState(t, m, b) != "deleting" {
		t.Fatal("identity mismatch reset to retryable")
	}
	if !reflect.DeepEqual(before, restoreTree(t, filepath.Join(b.destination, b.id))) {
		t.Fatal("identity mismatch changed files")
	}
}

func TestManagedRetentionNewDestinationPreservesOldCleanupHold(t *testing.T) {
	m, b, _ := retentionCancellationFixture(t)
	path := filepath.Join(b.destination, b.id)
	if err := os.WriteFile(filepath.Join(path, "manifest.json"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.retain(t.Context()); err == nil || retentionBundleState(t, m, b) != "cleanup_failed" {
		t.Fatal("old destination lacks genuine hold", err)
	}
	oldTree := restoreTree(t, b.destination)
	oldLedger := func() []string {
		rows, err := m.store.DB().Query(`SELECT sequence,id,destination,source_instance_id,manifest_sha256,state FROM managed_backup_bundles WHERE destination=? ORDER BY sequence`, b.destination)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var records []string
		for rows.Next() {
			var seq int64
			var old ownedBundle
			if err := rows.Scan(&seq, &old.id, &old.destination, &old.instance, &old.hash, &old.state); err != nil {
				t.Fatal(err)
			}
			records = append(records, fmt.Sprintf("%d/%+v", seq, old))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return records
	}
	before := oldLedger()
	cfg := m.config
	cfg.Destination = filepath.Join(t.TempDir(), "new-private-destination")
	replacement, err := NewManager(m.store, m.dataDir, cfg)
	if err != nil {
		t.Fatal("new destination refused", err)
	}
	if reports := runManaged(t, replacement, 2); len(reports) != 0 {
		t.Fatal("old destination hold poisoned new destination", reports)
	}
	var retained, deleted int
	if err := m.store.DB().QueryRow(`SELECT sum(state='retained'),sum(state='deleted') FROM managed_backup_bundles WHERE destination=? AND source_instance_id=?`, cfg.Destination, m.store.InstanceID()).Scan(&retained, &deleted); err != nil || retained != 1 || deleted != 1 {
		t.Fatal("new destination did not retain/prune owned bundles", retained, deleted, err)
	}
	if !reflect.DeepEqual(before, oldLedger()) || !reflect.DeepEqual(oldTree, restoreTree(t, b.destination)) {
		t.Fatal("destination selection altered old held ledger or bytes")
	}
	if err := m.retain(t.Context()); err == nil || retentionBundleState(t, m, b) != "cleanup_failed" {
		t.Fatal("old cleanup hold was cleared", err)
	}
}

func TestManagedRetentionRetriesCandidateMissingBeforeUnlink(t *testing.T) {
	m, b, _ := retentionCancellationFixture(t)
	path := filepath.Join(b.destination, b.id)
	parked := filepath.Join(b.destination, "parked-candidate")
	if err := os.Rename(path, parked); err != nil {
		t.Fatal(err)
	}
	if err := m.retain(t.Context()); err == nil || retentionBundleState(t, m, b) != "retained" {
		t.Fatal("read-only missing candidate acquired a cleanup hold", err)
	}
	if err := os.Rename(parked, path); err != nil {
		t.Fatal(err)
	}
	if err := m.retain(t.Context()); err != nil || retentionBundleState(t, m, b) != "deleted" {
		t.Fatal("restored candidate did not pass fresh verification", err)
	}
}

func TestManagedRetentionDeployDuringUnlinkReportsFailure(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
	bundles := retainedIntegrityBundles(t, m)
	if len(bundles) != 1 {
		t.Fatal("expected exactly one retained backup")
	}
	b := bundles[0]
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m.remove = func(_ context.Context, path string, _ Manifest) error {
		if err := os.Remove(filepath.Join(path, "manifest.sha256")); err != nil {
			t.Fatal(err)
		}
		cancel(backupphase.ErrCancelledByDeploy)
		return unavailable()
	}
	err := m.attempt(ctx)
	if !errors.Is(context.Cause(ctx), backupphase.ErrCancelledByDeploy) {
		t.Fatalf("did not reach partial unlink: %v", err)
	}
	if err == nil || errors.Is(err, errDeployCancelled) {
		t.Fatalf("partial deletion hidden as cancellation: %v", err)
	}
	backupCode(t, err, "backup_retention_failed")
	status, err := ReadStoreStatus(t.Context(), m.store)
	if err != nil || status.Retention == nil || status.Retention.State != "failed" ||
		status.Retention.Reason != "backup_retention_failed" || retentionBundleState(t, m, b) != "cleanup_failed" {
		t.Fatal(status.Retention, err)
	}
}

func TestManagedRetentionDeployCancellationErrorComposition(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
	}{
		{"direct", context.Canceled, true},
		{"cause", backupphase.ErrCancelledByDeploy, true},
		{"wrapped", fmt.Errorf("wrapped stop: %w", context.Canceled), true},
		{"joined pure", errors.Join(context.Canceled, backupphase.ErrCancelledByDeploy), true},
		{"verification interrupted", errManagedVerificationInterrupted, true},
		{"hard unavailable", unavailable(), false},
		{"hard invalid", invalid(), false},
		{"wrapped hard", fmt.Errorf("wrapped error: %w", invalid()), false},
		{"mixed", errors.Join(context.Canceled, errors.New("synthetic independent retention failure")), false},
		{"mixed safe", errors.Join(context.Canceled, unavailable()), false},
		{"nested mixed", fmt.Errorf("combined: %w", errors.Join(context.Canceled, invalid())), false},
		{"independent deadline", context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, m := newManagedFixture(t, 1)
			if err := m.attempt(t.Context()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			err := m.maintainWithRetention(ctx, false, func(context.Context) error {
				cancel(backupphase.ErrCancelledByDeploy)
				return tc.err
			})
			status, readErr := ReadStoreStatus(t.Context(), m.store)
			if readErr != nil || status.Retention == nil {
				t.Fatal(status, readErr)
			}
			if tc.retry {
				if !errors.Is(err, errDeployCancelled) || status.Retention.State != backupphase.CancelledByDeploy || status.Retention.Reason != "" {
					t.Fatalf("pure deploy stop not retryable: %+v %v", status.Retention, err)
				}
			} else {
				if err == nil || errors.Is(err, errDeployCancelled) || status.Retention.State != "failed" || status.Retention.Reason != "backup_retention_failed" {
					t.Fatalf("hard retention failure masked by deployment: %+v %v", status.Retention, err)
				}
				backupCode(t, err, "backup_retention_failed")
			}
		})
	}
}

func TestManagedRetentionPureDeployCancellationSettlesKnownDeletionBoundary(t *testing.T) {
	for _, afterDelete := range []bool{false, true} {
		t.Run(fmt.Sprintf("after_delete_%v", afterDelete), func(t *testing.T) {
			_, m := newManagedFixture(t, 1)
			if err := m.attempt(t.Context()); err != nil {
				t.Fatal(err)
			}
			b := retainedIntegrityBundles(t, m)[0]
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			m.remove = func(c context.Context, path string, manifest Manifest) error {
				if afterDelete {
					if err := removeManagedBundle(c, path, manifest); err != nil {
						return err
					}
					cancel(backupphase.ErrCancelledByDeploy)
					return nil
				}
				cancel(backupphase.ErrCancelledByDeploy)
				return removeManagedBundle(c, path, manifest)
			}
			err := m.attempt(ctx)
			if !errors.Is(err, errDeployCancelled) {
				t.Fatalf("pure deploy stop was not retryable: %v", err)
			}
			status, err := ReadStoreStatus(t.Context(), m.store)
			if err != nil || status.Retention == nil || status.Retention.State != backupphase.CancelledByDeploy || status.Retention.Reason != "" {
				t.Fatal(status.Retention, err)
			}
			want := "retained"
			if afterDelete {
				want = "deleted"
			}
			if state := retentionBundleState(t, m, b); state != want {
				t.Fatal("known deletion boundary lost", state, want)
			}
		})
	}
}

func TestManagedRetentionCancellationProvenanceFromCapacityAndStorage(t *testing.T) {
	_, m := newManagedFixture(t, 1)
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	_, err := bundleDiskBytes(ctx, t.TempDir())
	if !retentionDeployCancellationOnly(err) || !errors.Is(err, context.Canceled) {
		t.Fatalf("capacity lost explicit cancellation: %v", err)
	}
	if retentionDeployCancellationOnly(errors.Join(err, unavailable())) {
		t.Fatal("capacity cancellation hid independent failure")
	}
	storageErr := m.store.BackgroundWrite(ctx, func(context.Context, *sql.Tx) error {
		t.Fatal("cancelled writer admitted")
		return nil
	})
	if !core.IsClassifiedStorageCancellation(storageErr) || !retentionDeployCancellationOnly(storageErr) {
		t.Fatalf("classified storage cancellation lost: %v", storageErr)
	}
	if retentionDeployCancellationOnly(errors.Join(storageErr, invalid())) {
		t.Fatal("storage cancellation hid independent failure")
	}
	if retentionDeployCancellationOnly(retentionReadError(t.Context(), errors.Join(context.Canceled, unavailable()))) {
		t.Fatal("mixed read failure classified as cancellation")
	}
	if !retentionDeployCancellationOnly(retentionReadError(t.Context(), fmt.Errorf("driver: %w", context.Canceled))) {
		t.Fatal("pure read cancellation lost")
	}
}
