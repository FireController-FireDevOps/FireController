package instancehealth

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestThresholdsFollowInstanceSettings(t *testing.T) {
	store := fixturestore.Open(t, filepath.Join(t.TempDir(), "data"), "instancehealth-thresholds", EnsureSchema)
	if got := readThresholds(t.Context(), store); got != defaultThresholds() {
		t.Fatal("unset settings must keep the defaults", got)
	}
	for key, value := range map[string]string{
		settingsmodel.DiskWarnPercent: "20", settingsmodel.MemoryPercent: "90",
		settingsmodel.StuckSeconds: "3600", settingsmodel.RestoreProofDays: "15",
	} {
		desc, _ := settingsmodel.Lookup(key)
		if _, err := store.DB().ExecContext(t.Context(), `INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES('',?,1,?,'test','2026-12-18T00:00:00Z')`, desc.StorageKey(), value); err != nil {
			t.Fatal(err)
		}
	}
	want := defaultThresholds()
	want.diskWarn, want.memoryWarn, want.stuck, want.restoreProofMaxAge = 20, 90, time.Hour, 15*24*time.Hour
	if got := readThresholds(t.Context(), store); got != want {
		t.Fatal(got, want)
	}
}
