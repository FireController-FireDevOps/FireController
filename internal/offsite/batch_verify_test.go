package offsite

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestBatchVerificationExactReceiptAndRestart(t *testing.T) {
	f := newFixture(t)
	summary := f.bundle(t)
	p := &batchPreparation{work: t.TempDir()}
	archive := filepath.Join(t.TempDir(), "archive")
	r, err := p.linkArchive(t.Context(), summary, archive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	if !p.verified[r] {
		t.Fatal("preparation missing native validation")
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	tr := memory()
	s := &session{c: f.c, work: t.TempDir(), transport: tr, batch: p}
	tr.files[s.object(r, "archive.tar.gz")] = data
	if err = s.verifyRemote(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	tr.corruptDownload = true
	if err = s.verifyRemote(t.Context(), r); err == nil {
		t.Fatal("cached validation skipped remote hash")
	}
	tr.corruptDownload = false
	changed := r
	changed.EventSequence++
	if err = s.verifyRemote(t.Context(), changed); err == nil {
		t.Fatal("changed receipt reused proof")
	}
	// Fresh process-local state must establish its own native validation.
	fresh := &batchPreparation{}
	s.batch = fresh
	if len(fresh.verified) != 0 {
		t.Fatal("persisted cache")
	}
	if err = s.verifyRemote(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if !fresh.verified[r] {
		t.Fatal("restart did not validate")
	}
}

func TestBatchMeasuredExpansionBelowConfiguredMaximum(t *testing.T) {
	f := newFixture(t)
	summary := f.bundle(t)
	f.c.MaxBundleBytes = 2 << 30
	p := &batchPreparation{work: t.TempDir()}
	archive := filepath.Join(t.TempDir(), "archive")
	r, err := p.linkArchive(t.Context(), summary, archive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := openReceiptArchive(t.Context(), archive, r, f.c)
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	need, err := archiveExpansionBudget(t.Context(), bound, r, f.c)
	if err != nil {
		t.Fatal(err)
	}
	if need <= 0 || need >= f.c.MaxBundleBytes {
		t.Fatalf("not measured: %d", need)
	}
	t.Logf("archive=%d expansion allocation budget=%d configured bound=%d", r.ArchiveBytes, need, f.c.MaxBundleBytes)
}

func TestBatchVerificationSameOpenedReceiptThroughAllocationAndExtraction(t *testing.T) {
	f := newFixture(t)
	bundle := f.bundle(t)
	archive := filepath.Join(t.TempDir(), "local.tar.gz")
	receipt, err := pack(t.Context(), bundle.Path, archive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := openReceiptArchive(t.Context(), archive, receipt, f.c)
	if err != nil {
		t.Fatal(err)
	}
	defer bound.Close()
	// Both passes must rewind the same ordinary verified descriptor. The
	// allocation callback sees it consumed by sizing before extraction.
	if _, err := bound.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	admissions := 0
	p := &batchPreparation{space: func(dir string) (uint64, error) {
		admissions++
		offset, err := bound.Seek(0, io.SeekCurrent)
		if dir != filepath.Dir(stage) || err != nil || offset != receipt.ArchiveBytes {
			t.Fatalf("allocation was not preceded by sizing on the receipt descriptor: %s %d %v", dir, offset, err)
		}
		return 1 << 40, nil
	}}
	if err := p.validateVerifiedArchive(t.Context(), bound, stage, receipt, f.c); err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(stage, receipt.ID, "manifest.json"))
	original, originalErr := os.ReadFile(filepath.Join(bundle.Path, "manifest.json"))
	if admissions != 1 || !p.verified[receipt] || err != nil || originalErr != nil || string(manifestBytes) != string(original) {
		t.Fatalf("expected exact original manifest bytes and single allocation admission: %d %v %v", admissions, err, originalErr)
	}
}

func TestBatchVerificationRejectsAnotherOrdinaryArchiveWithoutAdmittingExpansion(t *testing.T) {
	f := newFixture(t)
	first := f.bundle(t)
	firstArchive := filepath.Join(t.TempDir(), "first.tar.gz")
	receipt, err := pack(t.Context(), first.Path, firstArchive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	second := f.bundle(t)
	secondArchive := filepath.Join(t.TempDir(), "second.tar.gz")
	other, err := pack(t.Context(), second.Path, secondArchive, f.c)
	if err != nil || other == receipt {
		t.Fatalf("expected a second valid, independently selected archive: %v", err)
	}
	p := &batchPreparation{
		verified: map[Receipt]bool{receipt: true},
		space: func(string) (uint64, error) {
			t.Fatal("wrong archive reached expansion admission")
			return 0, nil
		},
	}
	stage := t.TempDir()
	err = p.validateArchive(t.Context(), secondArchive, stage, receipt, f.c)
	wantCode(t, err, "offsite_archive_invalid")
	if files, err := os.ReadDir(stage); err != nil || len(files) != 0 {
		t.Fatalf("verification failure must leave stage empty: %v %v", files, err)
	}
}
