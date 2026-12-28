package offsite

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

func TestBatchHealthExistingDirectoryDoesNotReserveDestinationOrOutput(t *testing.T) {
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
	existingDir := filepath.Join(dir, "not-a-report")
	if err := os.Mkdir(existingDir, 0700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(existingDir, "sentinel")
	if err := os.WriteFile(sentinel, []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	a, nested, existing := filepath.Join(dir, "a.json"), filepath.Join(existingDir, "b.json"), filepath.Join(dir, "c.json")
	if err := backuphealth.WriteMirror(existing, backuphealth.Mirror{
		Version: 1, InstanceID: cs[2].InstanceID, Label: "Previous C",
		ObservedAt: time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), MaxAgeSeconds: 3600,
	}); err != nil {
		t.Fatal(err)
	}
	later := filepath.Join(dir, "later.json")
	reports := []batchHealthReport{
		{Config: b.Configs[0], Label: "Invalid directory", File: existingDir},
		{Config: b.Configs[1], Label: "Cloud B", File: nested},
		{Config: b.Configs[0], Label: "Cloud A", File: a},
		{Config: b.Configs[2], Label: "Cloud C", File: existing},
		{Config: b.Configs[2], Label: "Later C", File: later},
	}
	if err := writeJSON(filepath.Join(filepath.Dir(b.configPath), batchHealthFile), batchHealth{
		Version: 1, MaxAgeSeconds: 10800, Reports: reports,
	}); err != nil {
		t.Fatal(err)
	}
	b.health = loadBatchHealth(b)
	result, err := pushBatch(t.Context(), b, cs, ts)
	if err != nil || len(result.Destinations) != len(cs) {
		t.Fatalf("optional reporting changed transfer outcome: %+v %v", result, err)
	}
	for i, file := range []string{a, nested, existing} {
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
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "unrelated" {
		t.Fatalf("existing directory content changed: %q, %v", got, err)
	}
	if _, err := os.Lstat(later); !os.IsNotExist(err) {
		t.Fatalf("later duplicate displaced first usable existing mirror: %v", err)
	}
}
