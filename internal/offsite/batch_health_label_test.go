package offsite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

func TestBatchHealthInvalidLabelDoesNotReserveDestinationOrOutput(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	b.configPath = filepath.Join(filepath.Dir(b.Configs[0]), "batch.json")
	for i, config := range b.Configs {
		if err := writeJSON(config, cs[i]); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	a, bFile, c := filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json"), filepath.Join(dir, "c.json")
	reports := []batchHealthReport{
		{Config: b.Configs[0], Label: "", File: a},
		{Config: b.Configs[1], Label: " invalid", File: c},
		{Config: b.Configs[1], Label: strings.Repeat("x", 81), File: bFile},
		{Config: b.Configs[0], Label: "Cloud A", File: a},
		{Config: b.Configs[2], Label: "Cloud C", File: c},
		{Config: b.Configs[1], Label: "Cloud B", File: bFile},
		{Config: b.Configs[0], Label: "later valid", File: filepath.Join(dir, "other.json")},
	}
	if err := writeJSON(filepath.Join(filepath.Dir(b.configPath), batchHealthFile), batchHealth{
		Version: 1, MaxAgeSeconds: 10800, Reports: reports,
	}); err != nil {
		t.Fatal(err)
	}
	b.health = loadBatchHealth(b)
	result, err := pushBatch(t.Context(), b, cs, ts)
	if err != nil || len(result.Destinations) != len(cs) {
		t.Fatalf("optional reports changed batch outcome: %+v %v", result, err)
	}
	for i, file := range []string{a, bFile, c} {
		want := []string{"Cloud A", "Cloud B", "Cloud C"}[i]
		mirror, err := backuphealth.ReadMirror(file)
		if err != nil || mirror.Label != want || mirror.AttemptState != "complete" {
			t.Errorf("usable report for destination %d lost: %+v %v", i, mirror, err)
		}
		st := state(t, cs[i])
		if st.LastSuccess == nil || st.LastAttempt.State != "complete" {
			t.Errorf("destination %d lacks durable success: %+v", i, st)
		}
	}
	if _, err := backuphealth.ReadMirror(reports[len(reports)-1].File); err == nil {
		t.Fatal("later duplicate displaced first usable report")
	}
}

func TestBatchHealthUsesSharedLabelContract(t *testing.T) {
	_, b, cs, _ := batchFixture(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	report := batchHealthReport{Config: b.Configs[0], File: filepath.Join(dir, "mirror.json"), Label: "Valid é"}
	for _, label := range []string{"", " trailing ", "bad\nlabel", "\xff", strings.Repeat("é", 41)} {
		t.Run(label, func(t *testing.T) {
			if backuphealth.ValidLabel(label) {
				t.Fatal("fixture label is valid")
			}
			bad := report
			bad.Label = label
			h := batchHealth{configs: b.Configs, Reports: []batchHealthReport{bad, report}}
			got := h.forBatch(b, cs)
			if got == nil || len(got.Reports) != 1 || got.Reports[0] != report {
				t.Fatalf("invalid label reserved destination/output: %+v", got)
			}
		})
	}
}
