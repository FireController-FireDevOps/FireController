package backup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A protected copy that disappears is set aside and pruning carries on with
// the copies that remain; a fresh backup then takes its place.
func TestMissingKeeperIsSetAsideAndReplaced(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	if reports := runManaged(t, m, 3); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m)
	cfg := m.config
	cfg.Keep = 2
	m, err := NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(bundles[1].destination, bundles[1].id), filepath.Join(t.TempDir(), "moved")); err != nil {
		t.Fatal(err)
	}
	if err := m.maintain(t.Context()); err == nil {
		t.Fatal("dropped keeper raised no alert")
	}
	var reason string
	if err := f.store.DB().QueryRow(`SELECT reason FROM managed_backup_unusable WHERE bundle_id=?`, bundles[1].id).Scan(&reason); err != nil || reason != "missing" {
		t.Fatal("missing keeper not recorded", reason, err)
	}
	if retentionBundleState(t, m, bundles[0]) != "retained" || retentionBundleState(t, m, bundles[2]) != "retained" {
		t.Fatal("remaining copies changed while one keeper was dropped")
	}
	before, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.attempt(t.Context()); err != nil && !errors.Is(err, errManagedRetentionKeeperDropped) {
		t.Fatal(err)
	}
	after, err := ReadStatus(t.Context(), f.dir)
	if err != nil || after.LastSuccess == nil || after.LastSuccess.ID == before.LastSuccess.ID {
		t.Fatal("missing keeper blocked a fresh backup", err)
	}
	if after.Retention == nil || after.Retention.State != "complete" {
		t.Fatal("retention did not recover", after.Retention)
	}
}

func TestManagedKeeperSetAsideRequiresMatchingManifestDigest(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m)
	if len(bundles) != 1 {
		t.Fatalf("expected one fixture bundle, got %d", len(bundles))
	}
	bundle := bundles[0]
	ctx := t.Context()
	var exact string
	if err := f.store.DB().QueryRowContext(ctx, "SELECT manifest_sha256 FROM managed_backup_bundles WHERE id=?", bundle.id).Scan(&exact); err != nil {
		t.Fatal(err)
	}
	// A different well-formed digest, with the same bundle/source/destination.
	other := strings.Repeat("a", 64)
	if other == exact {
		other = strings.Repeat("b", 64)
	}
	if _, err := f.store.DB().ExecContext(ctx, `INSERT INTO managed_backup_unusable
		(bundle_id,destination,source_instance_id,manifest_sha256,reason,recorded_at)
		SELECT id,destination,source_instance_id,?,'corrupt',? FROM managed_backup_bundles WHERE id=?`, other, managedStamp(m.now()), bundle.id); err != nil {
		t.Fatal(err)
	}
	if held, err := m.unusableBytes(ctx); err != nil || held != 0 {
		t.Fatalf("nonmatching receipt attributed disk bytes to set-aside custody: %d, %v", held, err)
	}
	if keep, floor, err := m.retentionCount(ctx); err != nil || keep != 1 || floor {
		t.Fatalf("nonmatching receipt removed a verified keeper: %d, %t, %v", keep, floor, err)
	}

	// The same synthetic receipt counts when its identity is exact.
	if _, err := f.store.DB().ExecContext(ctx, "UPDATE managed_backup_unusable SET manifest_sha256=? WHERE bundle_id=?", exact, bundle.id); err != nil {
		t.Fatal(err)
	}
	if held, err := m.unusableBytes(ctx); err != nil || held <= 0 {
		t.Fatalf("matching receipt did not account for held bytes: %d, %v", held, err)
	}
	if keep, floor, err := m.retentionCount(ctx); err != nil || keep != 0 || floor {
		t.Fatalf("matching receipt did not remove the set-aside copy from the keeper set: %d, %t, %v", keep, floor, err)
	}
	if state := retentionBundleState(t, m, bundle); state != "retained" {
		t.Fatalf("read-only inventory changed retained ownership: %s", state)
	}
}

// An empty stand-in for a missing backup volume holds no registered copy, so
// nothing is set aside and no fresh backup lands there. Once the volume is
// back, the same copies are retained as before.
func TestMissingBackupVolumeSetsNothingAsideAndHoldsCreation(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	if reports := runManaged(t, m, 2); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m)
	before, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	root := m.config.Destination
	away := filepath.Join(t.TempDir(), "volume")
	if err := os.Rename(root, away); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.maintain(t.Context()); err == nil {
		t.Fatal("an unwitnessed destination passed retention")
	}
	if err := m.admitSnapshotGrowth(t.Context()); err == nil {
		t.Fatal("a fresh snapshot was admitted onto an empty stand-in")
	}
	var unusable int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM managed_backup_unusable`).Scan(&unusable); err != nil || unusable != 0 {
		t.Fatal("copies were set aside against a missing volume", unusable, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("something was written to the stand-in", entries, err)
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(away, root); err != nil {
		t.Fatal(err)
	}
	for _, b := range bundles {
		if retentionBundleState(t, m, b) != "retained" {
			t.Fatal("a missing volume changed retained ownership")
		}
	}
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal("the returned volume did not resume backups", err)
	}
	after, err := ReadStatus(t.Context(), f.dir)
	if err != nil || after.LastSuccess == nil || after.LastSuccess.ID == before.LastSuccess.ID {
		t.Fatal("no fresh backup after the volume returned", err)
	}
}

// When every registered copy is already set aside, a copy kept for
// inspection still witnesses the volume: its absence holds creation too.
func TestMissingVolumeHoldsCreationWhenAllCopiesAreSetAside(t *testing.T) {
	f, m := newManagedFixture(t, 3)
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	bundles := retainedIntegrityBundles(t, m)
	if _, err := f.store.DB().Exec(`INSERT INTO managed_backup_unusable(bundle_id,destination,source_instance_id,manifest_sha256,reason,recorded_at)
		SELECT id,destination,source_instance_id,manifest_sha256,'corrupt',? FROM managed_backup_bundles WHERE id=?`, managedStamp(m.now()), bundles[0].id); err != nil {
		t.Fatal(err)
	}
	if err := m.admitSnapshotGrowth(t.Context()); err != nil {
		t.Fatal("a present set-aside copy held creation", err)
	}
	root := m.config.Destination
	if err := os.Rename(root, filepath.Join(t.TempDir(), "volume")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.admitSnapshotGrowth(t.Context()); err == nil {
		t.Fatal("a fresh snapshot was admitted onto an empty stand-in")
	}
}
