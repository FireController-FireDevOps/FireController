package offsite

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

func TestBatchHealthCannotPopulateOtherDestinationState(t *testing.T) {
	for _, viaAlias := range []bool{false, true} {
		name := "direct"
		if viaAlias {
			name = "canonical alias"
		}
		t.Run(name, func(t *testing.T) {
			_, b, cs, ts := batchFixture(t)
			b.configPath = filepath.Join(filepath.Dir(b.Configs[0]), "batch.json")
			for i, path := range b.Configs {
				if err := writeJSON(path, cs[i]); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(cs[1].StateDir, 0700); err != nil {
				t.Fatal(err)
			}
			collision := filepath.Join(cs[1].StateDir, "offsite.json")
			if viaAlias {
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(cs[1].StateDir), alias); err != nil {
					t.Skipf("directory alias unavailable: %v", err)
				}
				collision = filepath.Join(alias, filepath.Base(cs[1].StateDir), "offsite.json")
			}
			// A directory sharing the lexical prefix with the protected directory
			// is a valid independent report destination.
			sibling := cs[1].StateDir + "-reports"
			if err := os.Mkdir(sibling, 0700); err != nil {
				t.Fatal(err)
			}
			safe := filepath.Join(sibling, "b.json")
			batchCollision := filepath.Join(b.StateDir, "unused-report.json")
			if err := writeJSON(filepath.Join(filepath.Dir(b.configPath), batchHealthFile), batchHealth{
				Version: 1, MaxAgeSeconds: 10800, Reports: []batchHealthReport{
					{Config: b.Configs[0], Label: "Cloud A", File: collision},
					{Config: b.Configs[1], Label: "Cloud B", File: safe},
					{Config: b.Configs[2], Label: "Cloud C", File: batchCollision},
				},
			}); err != nil {
				t.Fatal(err)
			}
			b.health = loadBatchHealth(b)
			result, err := pushBatch(t.Context(), b, cs, ts)
			if err != nil || len(result.Destinations) != 3 {
				t.Fatalf("report blocked backup execution: %+v %v", result, err)
			}
			for i, c := range cs {
				state, err := readState(c)
				if err != nil || state.LastSuccess == nil {
					t.Fatalf("destination %d lacks durable success: %+v %v", i, state, err)
				}
			}
			if _, err := backuphealth.ReadMirror(collision); err == nil {
				t.Fatal("destination ledger was replaced by a report")
			}
			if _, err := os.Lstat(batchCollision); !os.IsNotExist(err) {
				t.Fatalf("report created in shared batch state: %v", err)
			}
			mirror, err := backuphealth.ReadMirror(safe)
			if err != nil || mirror.Label != "Cloud B" || mirror.AttemptState != "complete" {
				t.Fatalf("valid sibling report lost: %+v %v", mirror, err)
			}
		})
	}
}

func TestBatchHealthProtectsInputsAndReservesFirstReport(t *testing.T) {
	_, b, cs, _ := batchFixture(t)
	dir := filepath.Dir(b.Configs[0])
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	b.PhaseLease = filepath.Join(dir, "phase.lock")
	b.configPath = filepath.Join(dir, "batch.json")
	safe := filepath.Join(dir, "mirror.json")
	h := batchHealth{configs: b.Configs}
	for _, file := range []string{b.PhaseLease, b.Configs[1], b.configPath, cs[1].RcloneConfig, cs[2].RcloneBinary, filepath.Join(dir, batchHealthFile), filepath.Join(cs[0].SourceRoot, "status.json")} {
		h.Reports = append(h.Reports, batchHealthReport{Config: b.Configs[0], Label: "unsafe", File: file})
	}
	first := batchHealthReport{Config: b.Configs[1], Label: "first", File: safe}
	other := batchHealthReport{Config: b.Configs[2], Label: "other", File: filepath.Join(dir, "other.json")}
	h.Reports = append(h.Reports, first,
		batchHealthReport{Config: b.Configs[1], Label: "unused", File: other.File},
		batchHealthReport{Config: b.Configs[2], Label: "later", File: safe}, other)
	got := h.forBatch(b, cs)
	if got == nil || len(got.Reports) != 2 || got.Reports[0] != first || got.Reports[1] != other {
		t.Fatalf("filtered reports: %+v", got)
	}
}
