package offsite

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
)

func TestBatchVerificationExactReceiptAndRestart(t *testing.T) {
	f := newFixture(t)
	summary := f.inspectedBundle(t)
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
	summary := f.inspectedBundle(t)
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
	first := f.inspectedBundle(t)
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
	wantCode(t, p.checkPackedArchive(t.Context(), secondArchive, first, receipt, f.c), "offsite_archive_invalid")
	// A valid archive of another bundle is not the one that was inspected.
	wantCode(t, p.checkPackedArchive(t.Context(), secondArchive, first, other, f.c), "offsite_archive_invalid")
	if p.verified[other] {
		t.Fatal("rejected archive was trusted")
	}
}

// The source can change between inspection and packing. The check reads only
// the packed bytes, so each kind of drift must stop the archive being trusted.
func TestBatchRefusesASourceThatChangedAfterInspection(t *testing.T) {
	for name, change := range map[string]func(string) error{
		"changed database": func(dir string) error {
			file, err := os.OpenFile(filepath.Join(dir, "firecontroller.sqlite"), os.O_RDWR, 0)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = file.WriteAt([]byte{0xff}, 4000)
			return err
		},
		"added file":      func(dir string) error { return os.WriteFile(filepath.Join(dir, "extra"), []byte("x"), 0600) },
		"missing sidecar": func(dir string) error { return os.Remove(filepath.Join(dir, "manifest.sha256")) },
		"changed manifest": func(dir string) error {
			file, err := os.OpenFile(filepath.Join(dir, "manifest.json"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer file.Close()
			_, err = file.WriteString("\n")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			summary := f.inspectedBundle(t)
			if err := change(summary.Path); err != nil {
				t.Fatal(err)
			}
			p := &batchPreparation{work: t.TempDir()}
			target := filepath.Join(t.TempDir(), "archive")
			_, err := p.linkArchive(t.Context(), summary, target, f.c)
			wantCode(t, err, "offsite_archive_invalid")
			if _, err := os.Stat(target); !os.IsNotExist(err) || p.receipt != nil || len(p.verified) != 0 {
				t.Fatalf("drifted source was kept: %v", err)
			}
		})
	}
}

func (f *fixture) inspectedBundle(t *testing.T) backup.InspectedSource {
	t.Helper()
	f.bundle(t)
	var p batchPreparation
	if _, mismatch, err := p.selectSource(t.Context(), f.c); err != nil || mismatch {
		t.Fatal(mismatch, err)
	}
	return *p.selected
}

func TestBatchRefusesReplacementWithSameSummary(t *testing.T) {
	f := newFixture(t)
	selected := f.inspectedBundle(t)
	dir := selected.Path
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var manifest backup.Manifest
	if err := json.Unmarshal(read("manifest.json"), &manifest); err != nil {
		t.Fatal(err)
	}
	db := read(manifest.Database.Path)
	db[71] ^= 1 // SQLite application ID, without changing the size or rows.
	write(manifest.Database.Path, db)
	manifest.Database.SHA256 = fmt.Sprintf("%x", sha256.Sum256(db))
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	write("manifest.json", body)
	write("manifest.sha256", fmt.Appendf(nil, "%x\n", sha256.Sum256(body)))
	other, mismatch, err := backup.InspectTransferSource(t.Context(), dir, f.c.InstanceID)
	if err != nil || mismatch || other.Summary != selected.Summary || other.ManifestSHA256 == selected.ManifestSHA256 {
		t.Fatalf("expected a distinct valid replacement with the same summary: %v", err)
	}
	p := &batchPreparation{work: t.TempDir()}
	target := filepath.Join(t.TempDir(), "archive")
	_, err = p.linkArchive(t.Context(), selected, target, f.c)
	wantCode(t, err, "offsite_archive_invalid")
	if _, err := os.Stat(target); !os.IsNotExist(err) || p.receipt != nil || len(p.verified) != 0 {
		t.Fatal("replacement kept as selected archive", err)
	}
}
