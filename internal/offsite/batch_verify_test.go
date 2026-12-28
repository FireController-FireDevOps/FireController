package offsite

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"os"
	"path/filepath"
	"runtime"
	"testing"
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
	var admissions int
	p.space = func(string) (uint64, error) { admissions++; return ^uint64(0), nil }
	if err = s.verifyRemote(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if admissions != 1 {
		t.Fatalf("exact receipt should admit only the compressed download, got %d probes", admissions)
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

func TestBatchVerificationConsumesTheHashedDescriptor(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires rename of an open file")
	}
	f := newFixture(t)
	archive := filepath.Join(t.TempDir(), "archive")
	r, err := packVerified(t.Context(), f.bundle(t), archive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}

	tr := memory()
	work := t.TempDir()
	download := filepath.Join(work, "verify.tar.gz")
	admissions := 0
	p := &batchPreparation{space: func(string) (uint64, error) {
		admissions++
		if admissions == 1 {
			return ^uint64(0), nil // compressed download admission
		}
		// At the expansion-admission boundary, move the private download
		// without changing its contents. A second pathname open would fail.
		if err := os.Rename(download, filepath.Join(work, "held-download")); err != nil {
			t.Fatal(err)
		}
		return ^uint64(0), nil
	}}
	s := &session{c: f.c, work: work, transport: tr, batch: p}
	tr.files[s.object(r, "archive.tar.gz")] = data
	if err := s.verifyRemote(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if admissions != 2 || !p.verified[r] {
		t.Fatal("full admission and native verification did not complete")
	}
}

func TestBatchMeasuredExpansionBelowConfiguredMaximum(t *testing.T) {
	f := newFixture(t)
	summary := f.inspectedBundle(t)
	f.c.MaxBundleBytes = 2 << 30
	// This fixture verifies measured expansion, not host capacity admission.
	// The archive is tiny even when its configured production cap is large.
	var probes int
	p := &batchPreparation{work: t.TempDir(), space: func(string) (uint64, error) {
		probes++
		if probes == 1 {
			return 4 << 30, nil
		}
		return 128 << 20, nil
	}}
	archive := filepath.Join(t.TempDir(), "archive")
	r, err := p.linkArchive(t.Context(), summary, archive, f.c)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := openReceiptArchive(t.Context(), archive, r, f.c)
	if err != nil {
		t.Fatal(err)
	}
	defer verified.Close()
	need, err := archiveExpansionBudget(t.Context(), verified, r, f.c)
	if err != nil {
		t.Fatal(err)
	}
	if probes != 2 || need <= 0 || need >= 128<<20 {
		t.Fatalf("not measured: %d", need)
	}
	const reserve = int64(1 << 20)
	refusalProbes := 0
	refusal := &batchPreparation{floor: reserve, space: func(string) (uint64, error) {
		refusalProbes++
		return uint64(need + reserve - 1), nil
	}}
	stage := filepath.Join(t.TempDir(), "expanded")
	err = refusal.validateVerifiedArchive(t.Context(), verified, stage, r, f.c)
	wantCode(t, err, "offsite_storage_headroom")
	if refusalProbes != 1 || len(refusal.verified) != 0 {
		t.Fatal("insufficient expansion space recorded verification")
	}
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Fatal("insufficient expansion space created staging", err)
	}
	t.Logf("archive=%d expansion allocation budget=%d configured bound=%d", r.ArchiveBytes, need, f.c.MaxBundleBytes)
}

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
	if _, err := p.selectSource(t.Context(), f.c); err != nil {
		t.Fatal(err)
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
	other, err := backup.InspectSource(t.Context(), dir)
	if err != nil || other.Summary != selected.Summary || other.ManifestSHA256 == selected.ManifestSHA256 {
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
