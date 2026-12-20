package backup

import (
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestManagedByteBudgetPrunesBelowCountLimitAndPreservesForeignFiles(t *testing.T) {
	f, m := newManagedFixture(t, 24)
	if reports := runManaged(t, m, 3); len(reports) != 0 {
		t.Fatal(reports)
	}
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	size, err := bundleDiskBytes(t.Context(), status.LastSuccess.Path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.config
	cfg.MaxBytes = size + size/2
	m, err = NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(cfg.Destination, "unowned.txt")
	if err = os.WriteFile(foreign, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = m.retain(t.Context()); err != nil {
		t.Fatal(err)
	}
	var retained int
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM managed_backup_bundles WHERE state='retained'`).Scan(&retained); err != nil || retained != 1 {
		t.Fatal(retained, err)
	}
	if _, err = Inspect(t.Context(), status.LastSuccess.Path); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(foreign); err != nil || string(body) != "keep me" {
		t.Fatal(err)
	}
}

func TestManagedByteBudgetKeepsLatestWhenOneCopyExceedsBudget(t *testing.T) {
	f, m := newManagedFixture(t, 24)
	if reports := runManaged(t, m, 2); len(reports) != 0 {
		t.Fatal(reports)
	}
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.config
	cfg.MaxBytes = 1
	m, err = NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = m.retain(t.Context()); !errors.Is(err, errManagedRetentionSafetyFloor) {
		t.Fatalf("expected distinct capacity outcome, got %v", err)
	}
	if _, err = Inspect(t.Context(), status.LastSuccess.Path); err != nil {
		t.Fatal("latest usable copy deleted", err)
	}
	var retained int
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM managed_backup_bundles WHERE state='retained'`).Scan(&retained); err != nil || retained != 1 {
		t.Fatal(retained, err)
	}
	// Start with retained maintenance debt, as an upgraded installation can.
	if err = m.update(t.Context(), func(r *managedRecord, _ *sql.Tx) error {
		r.Status.Retention = &RetentionStatus{AttemptedAt: managedStamp(m.now()), State: "failed", Reason: "backup_retention_failed"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	previous := status.LastSuccess.ID
	for range 2 {
		if err := m.attempt(t.Context()); err != nil {
			t.Fatal("size-only safety floor prevented the next backup", err)
		}
		current, err := ReadStatus(t.Context(), f.dir)
		if err != nil || current.LastSuccess == nil || current.LastSuccess.ID == previous ||
			current.Retention == nil || current.Retention.State != "complete" {
			t.Fatalf("next backup or retention did not settle: %+v, %v", current, err)
		}
		if _, err := Inspect(t.Context(), current.LastSuccess.Path); err != nil {
			t.Fatal("latest usable copy not retained", err)
		}
		if err := f.store.DB().QueryRow("SELECT count(*) FROM managed_backup_bundles WHERE state='retained'").Scan(&retained); err != nil || retained != 1 {
			t.Fatal(retained, err)
		}
		previous = current.LastSuccess.ID
	}

}

func TestManagedByteBudgetDoesNotPruneWithDamagedNewestKeeper(t *testing.T) {
	f, m := newManagedFixture(t, 24)
	if reports := runManaged(t, m, 2); len(reports) != 0 {
		t.Fatal(reports)
	}
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	size, err := bundleDiskBytes(t.Context(), status.LastSuccess.Path)
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.config
	cfg.MaxBytes = size + size/2
	m, err = NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(status.LastSuccess.Path, "manifest.json"), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	bundles := retainedIntegrityBundles(t, m)
	if len(bundles) != 2 || bundles[0].id != status.LastSuccess.ID {
		t.Fatalf("fixture did not select the damaged newest keeper: %+v", bundles)
	}
	older := bundles[1]
	olderPath := filepath.Join(older.destination, older.id)
	before := snapshotManagedCapacityFixture(t, olderPath)
	if len(before) < 2 {
		t.Fatalf("fixture older bundle has no members: %v", before)
	}
	if err = m.retain(t.Context()); err == nil {
		t.Fatal("damaged keeper permitted pruning")
	}
	if after := snapshotManagedCapacityFixture(t, olderPath); !maps.Equal(before, after) {
		t.Fatal("failed retention changed the older bundle's file tree or bytes")
	}
	if state := retentionBundleState(t, m, older); state != "retained" {
		t.Fatalf("older bundle state = %q, want retained", state)
	}
	var deleted int
	if err = f.store.DB().QueryRow(`SELECT count(*) FROM managed_backup_bundles WHERE state='deleted'`).Scan(&deleted); err != nil || deleted != 0 {
		t.Fatal(deleted, err)
	}
}

type managedCapacityFixtureEntry struct {
	mode fs.FileMode
	body string
}

// Capture only the test-created older bundle, including empty directories and
// exact member data. Do not treat an unchanged ledger as proof of intact files.
func snapshotManagedCapacityFixture(t *testing.T, root string) map[string]managedCapacityFixtureEntry {
	t.Helper()
	snapshot := make(map[string]managedCapacityFixtureEntry)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := managedCapacityFixtureEntry{mode: info.Mode()}
		if !entry.IsDir() {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("unexpected fixture member type at %s", relative)
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item.body = string(body)
		}
		snapshot[relative] = item
		return nil
	})
	if err != nil {
		t.Fatalf("read older bundle fixture: %v", err)
	}
	return snapshot
}

func TestManagedUnresolvedRetentionStopsGrowthOnlyAtBudget(t *testing.T) {
	for _, state := range []string{"deleting", "cleanup_failed"} {
		t.Run(state, func(t *testing.T) {
			f, m := newManagedFixture(t, 24)
			if reports := runManaged(t, m, 3); len(reports) != 0 {
				t.Fatal(reports)
			}
			if _, err := f.store.DB().Exec(`UPDATE managed_backup_bundles SET state=? WHERE sequence=(SELECT min(sequence) FROM managed_backup_bundles)`, state); err != nil {
				t.Fatal(err)
			}
			if err := m.admitSnapshotGrowth(t.Context()); err != nil {
				t.Fatal("ample budget unexpectedly blocked", err)
			}
			before, err := ReadStatus(t.Context(), f.dir)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(m.config.Destination)
			if err != nil {
				t.Fatal(err)
			}
			cfg := m.config
			cfg.MaxBytes = 1
			m, err = NewManager(f.store, f.dir, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.attempt(t.Context()); err == nil {
				t.Fatal("exhausted retention budget admitted new snapshot")
			}
			after, err := ReadStatus(t.Context(), f.dir)
			if err != nil {
				t.Fatal(err)
			}
			if after.LastSuccess.ID != before.LastSuccess.ID || after.LastAttempt.Reason != "backup_retention_failed" {
				t.Fatalf("after success=%+v attempt=%+v before=%+v", after.LastSuccess, after.LastAttempt, before.LastSuccess)
			}
			current, err := os.ReadDir(m.config.Destination)
			if err != nil || len(current) != len(entries) {
				t.Fatal("snapshot files changed", err)
			}
			var held int
			if err := f.store.DB().QueryRow(`SELECT count(*) FROM managed_backup_bundles WHERE state IN ('deleting','cleanup_failed')`).Scan(&held); err != nil || held != 1 {
				t.Fatal("custody changed", held, err)
			}
			if _, err := Inspect(t.Context(), before.LastSuccess.Path); err != nil {
				t.Fatal("latest backup damaged", err)
			}
		})
	}
}

func TestManagedExactlyFullRetentionKeepsExistingAndRefusesGrowthDuringHold(t *testing.T) {
	f, m := newManagedFixture(t, 24)
	if reports := runManaged(t, m, 2); len(reports) != 0 {
		t.Fatal(reports)
	}
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	size, err := bundleDiskBytes(t.Context(), status.LastSuccess.Path)
	if err != nil || size < 1 {
		t.Fatal(size, err)
	}
	if _, err := f.store.DB().Exec(`UPDATE managed_backup_bundles SET state='deleting' WHERE sequence=(SELECT min(sequence) FROM managed_backup_bundles)`); err != nil {
		t.Fatal(err)
	}
	cfg := m.config
	cfg.MaxBytes = size
	m, err = NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if keep, oversized, err := m.retentionCount(t.Context()); err != nil || keep != 1 || oversized {
		t.Fatalf("exactly fitting keeper rejected: keep=%d oversized=%v err=%v", keep, oversized, err)
	}
	if reached, err := m.retainedByteBudgetReached(t.Context()); err != nil || !reached {
		t.Fatalf("exactly fitting retained copy did not exhaust its byte budget: reached=%t err=%v", reached, err)
	}
	if err := m.admitSnapshotGrowth(t.Context()); err == nil {
		t.Fatal("exactly exhausted byte budget admitted growth with outstanding custody")
	}
	cfg.MaxBytes++
	m, err = NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if reached, err := m.retainedByteBudgetReached(t.Context()); err != nil || reached {
		t.Fatalf("retained copy with one byte remaining exhausted its byte budget: reached=%t err=%v", reached, err)
	}
	if err := m.admitSnapshotGrowth(t.Context()); err != nil {
		t.Fatal("one byte of remaining budget should admit growth", err)
	}
}

func TestManagedHeldGrowthCountsAllRetainedBytesNotKeep(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	if reports := runManaged(t, m, 3); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m)
	if len(bundles) != 3 {
		t.Fatalf("fixture retained %d bundles", len(bundles))
	}
	var total int64
	for _, b := range bundles[:2] {
		size, err := bundleDiskBytes(t.Context(), filepath.Join(b.destination, b.id))
		if err != nil || size == 0 {
			t.Fatal(size, err)
		}
		total += size
	}
	if _, err := f.store.DB().Exec(`UPDATE managed_backup_bundles SET state='cleanup_failed' WHERE id=?`, bundles[2].id); err != nil {
		t.Fatal(err)
	}
	cfg := m.config
	cfg.Keep, cfg.MaxBytes = 1, total+1
	m, err := NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.admitSnapshotGrowth(t.Context()); err != nil {
		t.Fatal("count overflow is not exhaustion with remaining bytes", err)
	}
	cfg.MaxBytes = total
	m, err = NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.admitSnapshotGrowth(t.Context()); err == nil {
		t.Fatal("over-count retained bytes must still exhaust the exact byte budget")
	}
}

func TestManagedRetainedByteBudgetCountsAllCopiesAtExactBoundary(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	if reports := runManaged(t, m, 2); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m)
	if len(bundles) != 2 {
		t.Fatalf("fixture retained %d bundles, want 2", len(bundles))
	}
	var total int64
	for _, b := range bundles {
		size, err := bundleDiskBytes(t.Context(), filepath.Join(b.destination, b.id))
		if err != nil || size < 1 {
			t.Fatalf("fixture bundle size: %d, %v", size, err)
		}
		total += size
	}
	cfg := m.config
	cfg.Keep = 1
	for _, tc := range []struct {
		budget  int64
		reached bool
	}{{total + 1, false}, {total, true}} {
		cfg.MaxBytes = tc.budget
		reader, err := NewManager(f.store, f.dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		got, err := reader.retainedByteBudgetReached(t.Context())
		if err != nil || got != tc.reached {
			t.Fatalf("budget %d, total %d: got %t, %v; want %t", tc.budget, total, got, err, tc.reached)
		}
	}
}

func TestManagedBundleCapacityCountsAcrossDirectoryBatches(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	const files = 140
	var want int64
	for i := range files {
		path := dir
		if i >= 132 {
			path = nested
		}
		body := make([]byte, i+1)
		if err := os.WriteFile(filepath.Join(path, fmt.Sprintf("%d.bin", i)), body, 0600); err != nil {
			t.Fatal(err)
		}
		want += int64(len(body))
	}
	if size, err := boundedBundleDiskBytes(t.Context(), dir, files+2); err != nil || size != want {
		t.Fatalf("at limit: size=%d want=%d error=%v", size, want, err)
	}
	if _, err := boundedBundleDiskBytes(t.Context(), dir, files+1); err == nil {
		t.Fatal("accepted directory entries beyond the aggregate bound")
	}
}
