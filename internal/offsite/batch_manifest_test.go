package offsite

import (
	"path/filepath"
	"testing"
)

func TestBatchBindsInspectionToPackedManifest(t *testing.T) {
	f := newFixture(t)
	f.bundle(t)
	p := &batchPreparation{work: t.TempDir()}
	s, mismatch, err := p.selectSource(t.Context(), f.c)
	if err != nil || mismatch || p.selected == nil || p.selected.ManifestSHA256 == "" || p.selected.Summary != s {
		t.Fatal("no inspected source", mismatch, err)
	}
	archive := filepath.Join(t.TempDir(), "packed")
	receipt, err := pack(t.Context(), s.Path, archive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	digest := p.selected.ManifestSHA256
	p.selected.ManifestSHA256 = "different"
	wantCode(t, p.checkPackedArchive(t.Context(), archive, *p.selected, receipt, f.c), "offsite_archive_invalid")
	if p.verified[receipt] {
		t.Fatal("different manifest marked verified")
	}
	p.selected.ManifestSHA256 = digest
	p.selected.UnreadableReviews = "synthetic warning"
	if err := p.checkPackedArchive(t.Context(), archive, *p.selected, receipt, f.c); err != nil {
		t.Fatal("matching manifest rejected", err)
	}
}
