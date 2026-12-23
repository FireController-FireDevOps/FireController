package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// managedWitnessLimit bounds how many registered siblings one check reads.
const managedWitnessLimit = 16

// destinationUnverified holds retention and creation when registered copies
// are missing and no intact registered copy remains beside them.
func destinationUnverified() error {
	return core.Fail("backup_retention_failed", "Registered backups are missing and no intact registered backup remains at the destination; check that the backup volume is present, or if those copies are really gone, select a new empty backup destination. Existing records are kept and no new backup is written here until then.", 503)
}

// managedDestinationWitness separates a lost copy from a lost destination. A
// missing child proves nothing when the backup volume itself is absent,
// unmounted or replaced by an empty directory. An intact, independently
// registered sibling must still be there: its manifest must match the digest
// registered at creation. Only the manifest is read, never the data, so the
// check stays cheap; it witnesses the destination, not that sibling's data.
func (m *Manager) managedDestinationWitness(ctx context.Context, missingID string) (os.FileInfo, error) {
	root := m.config.Destination
	before, err := os.Lstat(root)
	if err != nil || !before.IsDir() || privateDirectory(root, false) != nil || ctx.Err() != nil {
		return nil, destinationUnverified()
	}
	rows, err := m.store.DB().QueryContext(ctx, `SELECT id,manifest_sha256 FROM managed_backup_bundles WHERE id<>? AND destination=? AND source_instance_id=? AND state='retained' AND NOT EXISTS(SELECT 1 FROM managed_backup_unusable u WHERE u.bundle_id=managed_backup_bundles.id AND u.destination=managed_backup_bundles.destination AND u.source_instance_id=managed_backup_bundles.source_instance_id AND u.manifest_sha256=managed_backup_bundles.manifest_sha256) ORDER BY sequence DESC LIMIT ?`, missingID, root, m.store.InstanceID(), managedWitnessLimit)
	if err != nil {
		return nil, unavailable()
	}
	type sibling struct{ id, hash string }
	var siblings []sibling
	for rows.Next() {
		var s sibling
		if rows.Scan(&s.id, &s.hash) != nil {
			rows.Close()
			return nil, invalid()
		}
		siblings = append(siblings, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, unavailable()
	}
	for _, s := range siblings {
		if ctx.Err() != nil {
			return nil, unavailable()
		}
		if !backupID.MatchString(s.id) || !digest.MatchString(s.hash) {
			return nil, invalid()
		}
		body, err := readBounded(ctx, filepath.Join(root, s.id, "manifest.json"), maxManifestBytes)
		if err != nil {
			continue
		}
		hash := sha256.Sum256(body)
		if hex.EncodeToString(hash[:]) != s.hash {
			continue
		}
		after, err := os.Lstat(root)
		if err != nil || !os.SameFile(before, after) || ctx.Err() != nil {
			return nil, unavailable()
		}
		return before, nil
	}
	return nil, destinationUnverified()
}

// provenMissing reports a registered root proven absent from a destination
// that a registered sibling still witnesses. An absent root without that
// witness returns the witness error; a present root returns false.
func (m *Manager) provenMissing(ctx context.Context, id string) (bool, error) {
	_, missing, err := m.witnessedMissing(ctx, id)
	return missing != nil, err
}

// witnessedMissing also returns the missing keeper with the witnessed root,
// so setting it aside can check that root again in its own transaction.
func (m *Manager) witnessedMissing(ctx context.Context, id string) (os.FileInfo, *managedKeeperUnusable, error) {
	_, err := os.Lstat(filepath.Join(m.config.Destination, id))
	if !errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
		return nil, nil, nil
	}
	root, err := m.managedDestinationWitness(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return root, &managedKeeperUnusable{id: id, reason: "missing", root: root}, nil
}

// stillWitnessedMissing repeats the cheap part of the proof just before a
// missing copy is set aside: the destination is the very directory the
// sibling witnessed, and the copy is still absent from it. A volume
// remounted in between makes the copy present again, or the root another
// directory, and nothing is recorded.
func (m *Manager) stillWitnessedMissing(bad *managedKeeperUnusable) bool {
	if bad.root == nil {
		return false
	}
	current, err := os.Lstat(m.config.Destination)
	if err != nil || !os.SameFile(bad.root, current) {
		return false
	}
	_, err = os.Lstat(filepath.Join(m.config.Destination, bad.id))
	return errors.Is(err, os.ErrNotExist)
}

// newestRetainedRootMissing checks the newest usable registered copy before a
// new snapshot is written: a missing destination must not receive a fresh
// copy, or the old records would all be set aside against the wrong volume.
func (m *Manager) newestRetainedRootMissing(ctx context.Context) error {
	var id string
	err := m.store.DB().QueryRowContext(ctx, `SELECT id FROM managed_backup_bundles WHERE destination=? AND source_instance_id=? AND state='retained' AND NOT EXISTS(SELECT 1 FROM managed_backup_unusable u WHERE u.bundle_id=managed_backup_bundles.id AND u.destination=managed_backup_bundles.destination AND u.source_instance_id=managed_backup_bundles.source_instance_id AND u.manifest_sha256=managed_backup_bundles.manifest_sha256) ORDER BY sequence DESC LIMIT 1`, m.config.Destination, m.store.InstanceID()).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return m.setAsideCopiesPresent(ctx)
		}
		return unavailable()
	}
	if !backupID.MatchString(id) {
		return invalid()
	}
	_, err = m.provenMissing(ctx, id)
	return err
}

// setAsideCopiesPresent covers a destination whose every registered copy is
// set aside: one kept for inspection (any reason but missing) is still on
// disk unless the volume itself is gone, so its absence holds creation.
func (m *Manager) setAsideCopiesPresent(ctx context.Context) error {
	var id string
	err := m.store.DB().QueryRowContext(ctx, `SELECT u.bundle_id FROM managed_backup_unusable u JOIN managed_backup_bundles b ON b.id=u.bundle_id AND b.destination=u.destination AND b.source_instance_id=u.source_instance_id AND b.manifest_sha256=u.manifest_sha256 AND b.state='retained' WHERE u.destination=? AND u.source_instance_id=? AND u.reason<>'missing' ORDER BY b.sequence DESC LIMIT 1`, m.config.Destination, m.store.InstanceID()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return unavailable()
	}
	if !backupID.MatchString(id) {
		return invalid()
	}
	if _, err := os.Lstat(filepath.Join(m.config.Destination, id)); errors.Is(err, os.ErrNotExist) && ctx.Err() == nil {
		return destinationUnverified()
	} else if err != nil {
		return unavailable()
	}
	return nil
}
