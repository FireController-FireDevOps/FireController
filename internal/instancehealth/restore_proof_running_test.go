package instancehealth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestRunningRestoreProofKeepsAnEarlierFailureOpen(t *testing.T) {
	db, err := core.Open(t.Context(), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	dir := filepath.Join(t.TempDir(), "proof")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "restore-proof.json")
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	stamp := now.Format(time.RFC3339Nano)
	m := New(db, Config{RestoreProofFile: file})
	for state, keep := range map[string]bool{"running": true, "succeeded": false} {
		proof := backuphealth.RestoreProof{
			Version: 2, InstanceID: db.InstanceID(), AttemptID: strings.Repeat("a", 32), State: state,
			ObservedAt: stamp, LastAttemptAt: stamp, CustodyAcquiredAt: stamp,
			AttemptDeadlineAt: now.Add(2 * time.Hour).Format(time.RFC3339Nano),
			LastSuccessAt:     now.Add(-24 * time.Hour).Format(time.RFC3339Nano),
		}
		if state == "succeeded" {
			proof.CompletedAt, proof.LastSuccessAt = stamp, stamp
		}
		raw, _ := json.Marshal(proof)
		if err := os.WriteFile(file, raw, 0600); err != nil {
			t.Fatal(err)
		}
		f := m.restoreProof(t.Context(), now, thresholds{restoreProofMaxAge: 8 * 24 * time.Hour})
		if len(f.problems) != 0 || f.keep[""] != keep {
			t.Fatalf("%s: %+v", state, f)
		}
	}
}
