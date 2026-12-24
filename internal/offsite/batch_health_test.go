package offsite

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

func TestBatchReportsEachDestinationAndNeverFailsForIt(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	b.configPath = filepath.Join(filepath.Dir(b.Configs[0]), "batch.json")
	for i, path := range b.Configs {
		if err := writeJSON(path, cs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if loadBatchHealth(b) != nil {
		t.Fatal("reports without settings")
	}
	settings := filepath.Join(filepath.Dir(b.configPath), batchHealthFile)
	if err := os.WriteFile(settings, []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	if b.health = loadBatchHealth(b); b.health != nil {
		t.Fatal("invalid settings accepted")
	}
	first, second := filepath.Join(dir, "a.json"), filepath.Join(dir, "missing", "b.json")
	if err := writeJSON(settings, batchHealth{Version: 1, MaxAgeSeconds: 10800, Reports: []batchHealthReport{
		{Config: b.Configs[0], Label: "Cloud A", File: first}, {Config: b.Configs[1], Label: "Cloud B", File: second}}}); err != nil {
		t.Fatal(err)
	}
	b.health = loadBatchHealth(b)

	result, err := pushBatch(t.Context(), b, cs, ts)
	if err != nil || len(result.Destinations) != 3 {
		t.Fatal("a report that could not be written changed the batch", result, err)
	}
	got, err := backuphealth.ReadMirror(first)
	if err != nil || got.Label != "Cloud A" || got.AttemptState != "complete" || got.LastSnapshotAt == "" || got.MaxAgeSeconds != 10800 {
		t.Fatal(got, err)
	}
}

func TestBatchReportsARunningAttempt(t *testing.T) {
	_, b, cs, ts := batchFixture(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(b.Configs[0], cs[0]); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "a.json")
	b.health = &batchHealth{Version: 1, MaxAgeSeconds: 10800, Reports: []batchHealthReport{{Config: b.Configs[0], Label: "Cloud A", File: file}}, configs: b.Configs}
	during := ""
	space := func(string) (uint64, error) {
		if got, err := backuphealth.ReadMirror(file); err == nil && during == "" {
			during = got.AttemptState
		}
		return 1 << 40, nil
	}
	if _, err := pushBatchWithSpace(t.Context(), b, cs[:1], ts[:1], space); err == nil {
		t.Fatal("one destination for three configs was accepted")
	}
	b.Configs = b.Configs[:1]
	b.health.configs = b.Configs
	if _, err := pushBatchWithSpace(t.Context(), b, cs[:1], ts[:1], space); err != nil {
		t.Fatal(err)
	}
	if during != "running" {
		t.Fatal("the attempt was not reported while it ran", during)
	}
}
