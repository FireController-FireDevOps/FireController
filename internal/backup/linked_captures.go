package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// Captures never change once written, and almost all of them were already in
// the previous bundle. A new bundle hard-links those files instead of copying
// them: reading them all again evicted the live database from the page cache
// and refused page reads for minutes (22 Dec 2026).
//
// Linked bundles share one copy on disk, so a damaged file would pass from
// bundle to bundle. Each backup therefore copies about one file in
// captureRecopy again from its source, which heals it within a day or so of
// hourly backups. The offsite batch rehashes every file before it uploads.
const captureRecopy = 24

// linkBase is a retained bundle whose captures a new bundle may link.
type linkBase struct {
	dir     string
	started time.Time
	files   map[string]Artifact
}

// newestLinkBase reads the newest retained bundle's manifest. Any doubt
// returns nil, which copies every capture.
func (m *Manager) newestLinkBase(ctx context.Context, destination string) *linkBase {
	var id, hash string
	if m.store.DB().QueryRowContext(ctx, `SELECT id,manifest_sha256 FROM managed_backup_bundles b WHERE destination=? AND source_instance_id=? AND state='retained' AND NOT EXISTS(SELECT 1 FROM managed_backup_unusable u WHERE u.bundle_id=b.id AND u.destination=b.destination AND u.source_instance_id=b.source_instance_id AND u.manifest_sha256=b.manifest_sha256) ORDER BY sequence DESC LIMIT 1`, destination, m.store.InstanceID()).Scan(&id, &hash) != nil || !backupID.MatchString(id) {
		return nil
	}
	dir := filepath.Join(destination, id)
	body, err := readBounded(ctx, filepath.Join(dir, "manifest.json"), maxManifestBytes)
	if err != nil {
		return nil
	}
	sum := sha256.Sum256(body)
	var manifest Manifest
	if hex.EncodeToString(sum[:]) != hash || strictjson.Decode(body, &manifest) != nil || !validManifest(manifest) || manifest.ID != id {
		return nil
	}
	started, _ := canonicalTime(manifest.SnapshotStartedAt)
	base := &linkBase{dir: dir, started: started, files: make(map[string]Artifact, len(manifest.Artifacts))}
	for _, a := range manifest.Artifacts {
		base.files[a.Path] = a
	}
	return base
}

// link places the base bundle's copy of a capture at target. It reports false
// when the capture is new, was written since that bundle began, is due to be
// copied again, or cannot be linked.
func (b *linkBase) link(relative string, source os.FileInfo, id, target string) (Artifact, bool) {
	if b == nil {
		return Artifact{}, false
	}
	a, known := b.files[relative]
	if !known || a.Bytes != source.Size() || !source.ModTime().Before(b.started) {
		return Artifact{}, false
	}
	if pick := sha256.Sum256([]byte(id + relative)); pick[0]%captureRecopy == 0 {
		return Artifact{}, false
	}
	kept := filepath.Join(b.dir, filepath.FromSlash(relative))
	info, err := os.Lstat(kept)
	if err != nil || !info.Mode().IsRegular() || info.Size() != a.Bytes || os.Link(kept, target) != nil {
		return Artifact{}, false
	}
	return a, true
}
