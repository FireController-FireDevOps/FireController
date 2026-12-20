package backup

import (
	"database/sql"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
)

func TestManagedHealthUsesExistingSnapshotWithoutDestinationIO(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	if reports := runManaged(t, m, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	original, err := ReadStoreStatus(t.Context(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	before := backupRows(t, f.store.DB())
	moved := m.config.Destination + "-not-mounted"
	if err := os.Rename(m.config.Destination, moved); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(moved, m.config.Destination)
	actual, err := ReadStoreStatus(t.Context(), f.store)
	if err != nil || !reflect.DeepEqual(actual, original) {
		t.Fatal(actual, err)
	}
	tx, err := f.store.DB().BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	record, err := ReadHealthRecord(t.Context(), tx)
	tx.Rollback()
	if err != nil || !record.Configured || record.LastSnapshotAt != original.LastSuccess.SnapshotFinishedAt || record.SuccessInstance != f.store.InstanceID() || record.Interval != m.config.Interval {
		t.Fatal(record, err)
	}
	if !reflect.DeepEqual(before, backupRows(t, f.store.DB())) {
		t.Fatal("status read changed backup or coordination rows")
	}
}

func TestManagedHealthProjectsLegacyAttemptOnlyForOrdinaryInstance(t *testing.T) {
	const current = "instance_00000000000000000000000000000001"
	const predecessor = "instance_00000000000000000000000000000002"
	for _, tc := range []struct {
		name, recovery, stored, want string
	}{
		{"ordinary legacy", "ordinary", "", current},
		{"restored legacy", "coordination_active", "", ""},
		{"explicit predecessor", "coordination_active", predecessor, predecessor},
		{"explicit current", "coordination_active", current, current},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := &AttemptStatus{State: "failed", SourceInstanceID: tc.stored, FinishedAt: "2026-12-01T08:00:00Z"}
			got := projectLocalHealth(Status{State: "scheduled", LastAttempt: attempt}, RecoveryStatus{State: tc.recovery, InstanceID: current})
			if got.AttemptState != attempt.State || got.AttemptInstance != tc.want || got.LastAttemptAt != attempt.FinishedAt || attempt.SourceInstanceID != tc.stored {
				t.Fatal(got, attempt)
			}
		})
	}
}

func TestManagedHealthSeparatesRetainedWarningFromPredecessorAttempt(t *testing.T) {
	const current = "instance_00000000000000000000000000000001"
	const predecessor = "instance_00000000000000000000000000000002"
	const stamp = "2026-12-01T08:00:00Z"
	now := time.Date(2026, time.December, 1, 8, 30, 0, 0, time.UTC)
	recovery := RecoveryStatus{State: "coordination_active", InstanceID: current}
	status := Status{
		State: "scheduled", Interval: "1h", Timeout: "5m",
		LastAttempt: &AttemptStatus{State: "failed", SourceInstanceID: predecessor, FinishedAt: stamp},
		LastSuccess: &Summary{SourceInstanceID: predecessor, SnapshotFinishedAt: stamp},
		Retention:   &RetentionStatus{State: "failed", AttemptedAt: stamp},
	}
	transition := backuphealth.Local(projectLocalHealth(status, recovery), current, now)
	if transition.State != "failed" || transition.Reason != "retention_failed" || transition.LastAttemptAt != "" || transition.LastSuccessAt != "" {
		t.Fatalf("retained warning was lost or predecessor times attributed: %+v", transition)
	}
	// This is a separate normal current-generation observation, not a rewrite
	// or expiry rule for the predecessor's retained operator history.
	next := Status{
		State: "scheduled", Interval: status.Interval, Timeout: status.Timeout,
		LastAttempt: &AttemptStatus{State: "complete", SourceInstanceID: current, FinishedAt: stamp},
		LastSuccess: &Summary{SourceInstanceID: current, SnapshotFinishedAt: stamp},
	}
	currentHealth := backuphealth.Local(projectLocalHealth(next, recovery), current, now)
	if currentHealth.State != "healthy" || currentHealth.Reason != "" || currentHealth.LastAttemptAt != stamp || currentHealth.LastSuccessAt != stamp {
		t.Fatalf("normal current observation did not supply its own health: %+v", currentHealth)
	}
}
