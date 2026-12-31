package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Managed backup work records what it is about to do before it touches the
// destination. The next attempt holds the same exclusive lease, so nothing
// else is still running, and it first finishes or undoes what was recorded.

// createRecorded records the bundle ID before anything is staged under it.
func (m *Manager) createRecorded(ctx context.Context, store *core.Store, dataDir, destination string) (createdBundle, error) {
	id := core.NewID("backup")
	if err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// This instance's earlier creation is settled by now. Any other row
		// came with a restored copy and names its predecessor's files.
		if _, err := tx.ExecContext(ctx, `DELETE FROM managed_backup_publications`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO managed_backup_publications(bundle_id,destination,source_instance_id) VALUES(?,?,?)`, id, destination, m.store.InstanceID())
		return err
	}); err != nil {
		return createdBundle{}, err
	}
	b, err := createManaged(ctx, store, id, dataDir, destination, m.newestLinkBase(ctx, destination))
	b.Origin = Origin{} // Never in the live record; see Origin.
	return b, err
}

// insertCreated takes ownership of a completed bundle and clears its record.
func (m *Manager) insertCreated(ctx context.Context, tx *sql.Tx, b createdBundle) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO managed_backup_bundles(id,destination,source_instance_id,manifest_sha256,created_at,state) VALUES(?,?,?,?,?,'retained')`, b.ID, filepath.Dir(b.Path), b.SourceInstanceID, b.hash, managedStamp(m.now())); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM managed_backup_publications WHERE bundle_id=?`, b.ID)
	return err
}

// settleCreation resolves a creation that never reached registration. A
// staging directory is discarded. A published bundle is registered once its
// bytes match its own manifest. A published directory that does not is left on
// disk and reported once: it is no backup, but it may hold someone's files.
func (m *Manager) settleCreation(ctx context.Context) error {
	var id, destination string
	err := m.store.DB().QueryRowContext(ctx, `SELECT bundle_id,destination FROM managed_backup_publications WHERE source_instance_id=?`, m.store.InstanceID()).Scan(&id, &destination)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return unavailable()
	}
	if !backupID.MatchString(id) || !filepath.IsAbs(destination) {
		return invalid()
	}
	err = m.settlePublished(ctx, id, destination)
	if err == nil {
		return nil
	}
	if isBackupInvalid(err) && ctx.Err() == nil || destination != m.config.Destination {
		// Files at a destination no longer configured cannot stop new copies.
		emitManagedBackupDiagnostic(ctx, slog.LevelWarn, "Unfinished managed backup left on disk", "bundle_id", id)
		if clearErr := m.clearCreation(ctx, id); clearErr != nil {
			return clearErr
		}
		if destination != m.config.Destination {
			return nil
		}
		return core.Fail("backup_registration_failed", "An unfinished backup did not match its manifest; it was left on disk and is not a backup.", 503)
	}
	return err
}

func (m *Manager) clearCreation(ctx context.Context, id string) error {
	return m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM managed_backup_publications WHERE bundle_id=?`, id)
		return err
	})
}

func (m *Manager) settlePublished(ctx context.Context, id, destination string) error {
	if err := os.RemoveAll(bundleStagingPath(destination, id)); err != nil {
		return unavailable()
	}
	path := filepath.Join(destination, id)
	owned, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return m.clearCreation(ctx, id)
	}
	if err != nil {
		return unavailable()
	}
	manifest, err := inspectBundleIntegrity(ctx, path)
	if ctx.Err() != nil {
		return unavailable()
	}
	if err != nil {
		return err
	}
	if manifest.SourceInstanceID != m.store.InstanceID() {
		return invalid()
	}
	hash, err := manifestHash(manifest)
	if err != nil {
		return err
	}
	completed, err := checkedSummary(ctx, manifest, path, path, "complete")
	if err != nil {
		return err
	}
	completed.Origin = Origin{} // Never in the live record; see Origin.
	b := createdBundle{Summary: completed, manifest: manifest, hash: hash, owned: owned}
	if err = m.update(ctx, func(r *managedRecord, tx *sql.Tx) error {
		r.Status.LastSuccess = &b.Summary
		return m.insertCreated(ctx, tx, b)
	}); err != nil {
		return err
	}
	emitManagedBackupDiagnostic(ctx, slog.LevelInfo, "Unfinished managed backup registered", "bundle_id", id)
	return nil
}

// settleDeletions finishes deletions whose removal was interrupted. Each row
// was verified before it became deleting, so its recorded manifest hash is
// enough to continue. Files that no longer fit that record stay on disk as
// cleanup_failed for an operator.
func (m *Manager) settleDeletions(ctx context.Context) error {
	rows, err := m.store.DB().QueryContext(ctx, `SELECT id,destination,source_instance_id,manifest_sha256,state FROM managed_backup_bundles WHERE source_instance_id=? AND state='deleting' ORDER BY sequence`, m.store.InstanceID())
	if err != nil {
		return unavailable()
	}
	var pending []ownedBundle
	for rows.Next() {
		var b ownedBundle
		if err = rows.Scan(&b.id, &b.destination, &b.instance, &b.hash, &b.state); err != nil {
			rows.Close()
			return unavailable()
		}
		pending = append(pending, b)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return unavailable()
	}
	for _, b := range pending {
		if _, err = os.Stat(b.destination); err != nil {
			// An unreachable destination says nothing about the bundle.
			if b.destination == m.config.Destination {
				return unavailable()
			}
			continue
		}
		state, err := m.finishDeletion(ctx, b)
		if err != nil {
			if isBackupInvalid(err) && ctx.Err() == nil {
				return m.cleanupFailed(ctx, b.id)
			}
			return err
		}
		if err = m.settleDeleting(b, state); err != nil {
			return err
		}
	}
	return nil
}

// finishDeletion returns the state the interrupted deletion ended in.
func (m *Manager) finishDeletion(ctx context.Context, b ownedBundle) (string, error) {
	if !backupID.MatchString(b.id) {
		return "", invalid()
	}
	path := filepath.Join(b.destination, b.id)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return "deleted", syncDirectory(b.destination)
	} else if err != nil {
		return "", unavailable()
	}
	if privateDirectory(path, false) != nil {
		return "", invalid()
	}
	if _, err := os.Lstat(filepath.Join(path, "manifest.sha256")); err == nil {
		// Removal takes this file first, so the bundle is untouched and the
		// ordinary pass decides again whether it may go.
		return "retained", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", unavailable()
	}
	var manifest Manifest
	expected := map[string]bool{"manifest.json": true, "firecontroller.sqlite": true}
	if _, err := os.Lstat(filepath.Join(path, "manifest.json")); errors.Is(err, os.ErrNotExist) {
		// Removal takes the manifest last, so only the directory may be left.
		expected = nil
	} else if err != nil {
		return "", unavailable()
	} else {
		body, err := readBounded(ctx, filepath.Join(path, "manifest.json"), maxManifestBytes)
		if err != nil {
			return "", err
		}
		if json.Unmarshal(body, &manifest) != nil || !validManifest(manifest) || manifest.ID != b.id {
			return "", invalid()
		}
		if hash, err := manifestHash(manifest); err != nil || hash != b.hash {
			return "", invalid()
		}
		for _, artifact := range manifest.Artifacts {
			expected[artifact.Path] = true
		}
	}
	if err := checkRemainingFiles(path, expected); err != nil {
		return "", err
	}
	if err := m.remove(ctx, path, manifest); err != nil {
		if errors.Is(err, errManagedRemovalNotStarted) || errors.Is(err, errManagedRemovalInterrupted) {
			return "", unavailable()
		}
		return "", invalid()
	}
	return "deleted", syncDirectory(b.destination)
}

// checkRemainingFiles refuses anything the removal would not itself take.
func checkRemainingFiles(root string, expected map[string]bool) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return unavailable()
	}
	for _, entry := range entries {
		switch name := entry.Name(); name {
		case "review-captures", "hosted-review-captures", "cli-exhaustion-captures":
			if !entry.IsDir() {
				return invalid()
			}
			children, err := os.ReadDir(filepath.Join(root, name))
			if err != nil {
				return unavailable()
			}
			for _, child := range children {
				if !expected[name+"/"+child.Name()] {
					return invalid()
				}
			}
		default:
			if !expected[name] {
				return invalid()
			}
		}
	}
	return nil
}
