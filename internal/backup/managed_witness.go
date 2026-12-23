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
	return core.Fail("backup_retention_failed", "Registered backups are missing and no intact registered backup remains at the destination; check that the backup volume is present. Existing records are kept and no new backup is written there until the destination can be verified.", 503)
}

// managedDestinationWitness separates a lost copy from a lost destination. A
// missing child proves nothing when the backup volume itself is absent,
// unmounted or replaced by an empty directory. An intact, independently
// registered sibling must still be there: its manifest must match the digest
// registered at creation. Only the manifest is read, never the data, so the
// check stays cheap; it witnesses the destination, not that sibling's data.
func (m *Manager) managedDestinationWitness(ctx context.Context, missingID string) error {
	root := m.config.Destination
	before, err := os.Lstat(root)
	if err != nil || !before.IsDir() || privateDirectory(root, false) != nil || ctx.Err() != nil {
		return destinationUnverified()
	}
	rows, err := m.store.DB().QueryContext(ctx, `SELECT id,manifest_sha256 FROM managed_backup_bundles WHERE id<>? AND destination=? AND source_instance_id=? AND state='retained' AND NOT EXISTS(SELECT 1 FROM managed_backup_unusable u WHERE u.bundle_id=managed_backup_bundles.id AND u.destination=managed_backup_bundles.destination AND u.source_instance_id=managed_backup_bundles.source_instance_id AND u.manifest_sha256=managed_backup_bundles.manifest_sha256) ORDER BY sequence DESC LIMIT ?`, missingID, root, m.store.InstanceID(), managedWitnessLimit)
	if err != nil {
		return unavailable()
	}
	type sibling struct{ id, hash string }
	var siblings []sibling
	for rows.Next() {
		var s sibling
		if rows.Scan(&s.id, &s.hash) != nil {
			rows.Close()
			return invalid()
		}
		siblings = append(siblings, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return unavailable()
	}
	for _, s := range siblings {
		if ctx.Err() != nil {
			return unavailable()
		}
		if !backupID.MatchString(s.id) || !digest.MatchString(s.hash) {
			return invalid()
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
			return unavailable()
		}
		return nil
	}
	return destinationUnverified()
}

// provenMissing reports a registered root proven absent from a destination
// that a registered sibling still witnesses. An absent root without that
// witness returns the witness error; a present root returns false.
func (m *Manager) provenMissing(ctx context.Context, id string) (bool, error) {
	_, err := os.Lstat(filepath.Join(m.config.Destination, id))
	if !errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
		return false, nil
	}
	if err := m.managedDestinationWitness(ctx, id); err != nil {
		return false, err
	}
	return true, nil
}

// newestRetainedRootMissing checks the newest usable registered copy before a
// new snapshot is written: a missing destination must not receive a fresh
// copy, or the old records would all be set aside against the wrong volume.
func (m *Manager) newestRetainedRootMissing(ctx context.Context) error {
	var id string
	err := m.store.DB().QueryRowContext(ctx, `SELECT id FROM managed_backup_bundles WHERE destination=? AND source_instance_id=? AND state='retained' AND NOT EXISTS(SELECT 1 FROM managed_backup_unusable u WHERE u.bundle_id=managed_backup_bundles.id AND u.destination=managed_backup_bundles.destination AND u.source_instance_id=managed_backup_bundles.source_instance_id AND u.manifest_sha256=managed_backup_bundles.manifest_sha256) ORDER BY sequence DESC LIMIT 1`, m.config.Destination, m.store.InstanceID()).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return unavailable()
	}
	if !backupID.MatchString(id) {
		return invalid()
	}
	_, err = m.provenMissing(ctx, id)
	return err
}
