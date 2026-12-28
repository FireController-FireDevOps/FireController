package offsite

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
)

const archiveMetadataMargin int64 = 16 << 20

func (p *batchPreparation) spaceProbe() func(string) (uint64, error) {
	probe := p.space
	if probe == nil {
		probe = availableBytes
	}
	return probe
}

func (p *batchPreparation) admit(dir string, additional int64) error {
	return checkBatchHeadroom(p.spaceProbe(), dir, p.floor, additional)
}

func (p *batchPreparation) packBudget(dir string, maxBytes int64) (int64, error) {
	available, err := p.spaceProbe()(dir)
	if err != nil {
		return 0, failure("offsite_storage_unavailable")
	}
	// Leave room for allocation rounding and filesystem metadata in addition
	// to the operator's reserve. The compressed writer enforces the result.
	reserve := uint64(p.floor) + uint64(archiveMetadataMargin)
	if available <= reserve {
		return 0, failure("offsite_storage_headroom")
	}
	return int64(min(uint64(maxBytes), available-reserve)), nil
}

// checkPackedArchive proves that a just-packed archive holds the bundle that
// source inspection fully validated: every file matches the size and hash in
// the bundle's own manifest, and the manifest describes that same bundle. The
// source can change while it is packed, so the packed bytes are what count.
// Equal bytes need no second extraction or database inspection.
func (p *batchPreparation) checkPackedArchive(ctx context.Context, archive string, s backup.Summary, r Receipt, c Config) error {
	f, err := openReceiptArchive(ctx, archive, r, c)
	if err != nil {
		return err
	}
	defer f.Close()
	var v backup.StreamVerifier
	err = walkArchive(ctx, f, r, c, func(hdr *tar.Header, tr io.Reader) error {
		if v.Add(ctx, strings.TrimPrefix(hdr.Name, r.ID+"/"), tr) != nil {
			return failure("offsite_archive_invalid")
		}
		return nil
	})
	if err != nil {
		return err
	}
	packed, err := v.Finish(r.ID)
	packed.Path, packed.State = s.Path, s.State
	if err != nil {
		return failure("offsite_archive_invalid")
	}
	// The stream has no database reader for the local warning list. Only
	// carry that list over after proving the exact inspected manifest.
	if p.selected != nil {
		if packed.ManifestSHA256 != p.selected.ManifestSHA256 || p.selected.Summary != s {
			return failure("offsite_archive_invalid")
		}
		packed.UnreadableReviews = p.selected.UnreadableReviews
	}
	if packed.Summary != s {
		return failure("offsite_archive_invalid")
	}
	p.markVerified(r)
	return nil
}

// Trust is exact-receipt only. Every destination still downloads and hashes
// its own bytes. Equal bytes need not repeat extraction and database
// inspection that already succeeded in this same batch, or that succeeded
// before a persisted pending archive with those bytes was recorded.
func (p *batchPreparation) validateVerifiedArchive(ctx context.Context, f *os.File, stage string, r Receipt, c Config) error {
	need, err := archiveExpansionBudget(ctx, f, r, c)
	if err != nil {
		return err
	}
	if err = p.admit(filepath.Dir(stage), need); err != nil {
		return err
	}
	if _, err = unpackVerifiedArchive(ctx, f, stage, r, c); err != nil {
		return err
	}
	p.markVerified(r)
	return nil
}

func (p *batchPreparation) markVerified(r Receipt) {
	if p.verified == nil {
		p.verified = make(map[Receipt]bool)
	}
	p.verified[r] = true
}

// Measure the hash-bound archive before creating its expanded files. Budget
// regular files at conservative 64KiB allocation units and directory metadata
// separately; the bounded gzip stream remains subject to MaxBundleBytes.
// This is not a universal filesystem quota: the configured reserve also covers
// filesystem metadata and unrelated writers, as for every prospective check.
func archiveExpansionBudget(ctx context.Context, f *os.File, r Receipt, c Config) (int64, error) {
	const unit int64 = 64 << 10
	var bytes int64
	dirs := map[string]bool{}
	err := walkArchive(ctx, f, r, c, func(hdr *tar.Header, tr io.Reader) error {
		bytes += ((hdr.Size + unit - 1) / unit) * unit
		for d := path.Dir(hdr.Name); d != "."; d = path.Dir(d) {
			dirs[d] = true
			if len(dirs) > 800024 {
				return failure("offsite_size_limit")
			}
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return failure("offsite_archive_invalid")
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return bytes + int64(len(dirs))*unit + archiveMetadataMargin, nil
}
