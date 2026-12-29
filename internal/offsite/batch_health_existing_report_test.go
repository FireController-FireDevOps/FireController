package offsite

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

func TestBatchHealthInvalidExistingReportDoesNotReserveDestination(t *testing.T) {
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
	bad, a, existing := filepath.Join(dir, "invalid.json"), filepath.Join(dir, "a.json"), filepath.Join(dir, "b.json")
	const invalidBody = "{}\n"
	if err := os.WriteFile(bad, []byte(invalidBody), 0600); err != nil {
		t.Fatal(err)
	}
	if err := backuphealth.WriteMirror(existing, backuphealth.Mirror{
		Version: 1, InstanceID: cs[1].InstanceID, Label: "Previous B",
		ObservedAt: time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), MaxAgeSeconds: 3600,
	}); err != nil {
		t.Fatal(err)
	}
	later := filepath.Join(dir, "later.json")
	reports := []batchHealthReport{
		{Config: b.Configs[0], Label: "Invalid existing report", File: bad},
		{Config: b.Configs[0], Label: "Cloud A", File: a},
		{Config: b.Configs[1], Label: "Cloud B", File: existing},
		{Config: b.Configs[1], Label: "Later B", File: later},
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
	for i, c := range cs {
		st := state(t, c)
		if st.LastSuccess == nil || st.LastAttempt.State != "complete" {
			t.Errorf("destination %d lacks durable success: %+v", i, st)
		}
	}
	for i, file := range []string{a, existing} {
		want := []string{"Cloud A", "Cloud B"}[i]
		mirror, err := backuphealth.ReadMirror(file)
		if err != nil || mirror.Label != want || mirror.AttemptState != "complete" {
			t.Errorf("usable report for destination %d lost: %+v %v", i, mirror, err)
		}
	}
	if body, err := os.ReadFile(bad); err != nil || string(body) != invalidBody {
		t.Fatalf("invalid existing output was overwritten: %q, %v", body, err)
	}
	if _, err := os.Lstat(later); !os.IsNotExist(err) {
		t.Fatalf("later duplicate displaced first usable existing mirror: %v", err)
	}
}

func TestBatchHealthUnusableParentDoesNotReserveDestination(t *testing.T) {
	_, b, configs, _ := batchFixture(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	valid := batchHealthReport{Config: b.Configs[0], Label: "Fallback", File: filepath.Join(dir, "good.json")}
	for _, name := range []string{"missing", "shared", "link", "read-only", "no-search"} {
		t.Run(name, func(t *testing.T) {
			parent := filepath.Join(dir, name)
			switch name {
			case "read-only", "no-search":
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("requires an unprivileged Unix user")
				}
				mode := os.FileMode(0500)
				if name == "no-search" {
					mode = 0600
				}
				if err := os.Mkdir(parent, mode); err != nil {
					t.Fatal(err)
				}
			case "shared":
				if runtime.GOOS == "windows" {
					t.Skip("directory permission bits do not apply on Windows")
				}
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(parent, 0755); err != nil {
					t.Fatal(err)
				}
			case "link":
				if err := os.Symlink(dir, parent); err != nil {
					t.Skipf("directory links unavailable: %v", err)
				}
			}
			first := batchHealthReport{Config: valid.Config, Label: "First", File: filepath.Join(parent, "report.json")}
			h := batchHealth{Reports: []batchHealthReport{first, valid}}
			got := h.forBatch(b, configs)
			if got == nil || len(got.Reports) != 1 || got.Reports[0] != valid {
				t.Fatalf("expected fallback report, got %+v", got)
			}
		})
	}
}
