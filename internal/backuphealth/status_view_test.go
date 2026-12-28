package backuphealth

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBackupStatusSeparatesTransferAndSourceSnapshot(t *testing.T) {
	const instance = "instance_00000000000000000000000000000001"
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	const snapshot = "2026-12-15T09:45:00Z"
	const transfer = "2026-12-15T09:55:00Z"
	m := Mirror{Version: 1, InstanceID: instance, ObservedAt: "2026-12-15T09:59:00Z", Label: "Archive", MaxAgeSeconds: 3600, LastSnapshotAt: snapshot, LastAttemptAt: transfer}
	for _, tc := range []struct {
		name, state, instance, observed, attempt, wantTransfer, wantSnapshot string
	}{
		{"ordinary later transfer", "complete", instance, m.ObservedAt, transfer, transfer, snapshot},
		{"clock stepped backward", "complete", instance, m.ObservedAt, "2026-12-15T09:40:00Z", "2026-12-15T09:40:00Z", snapshot},
		{"unchanged", "unchanged", instance, m.ObservedAt, transfer, "", snapshot},
		{"cancelled during deploy", "cancelled_by_deploy", instance, m.ObservedAt, transfer, "", snapshot},
		{"failed", "failed", instance, m.ObservedAt, transfer, "", snapshot},
		{"running", "running", instance, m.ObservedAt, transfer, "", snapshot},
		{"foreign", "complete", "foreign", m.ObservedAt, transfer, "", ""},
		{"report after checked clock", "complete", instance, "2026-12-15T10:01:00Z", transfer, "", ""},
		{"attempt after report", "complete", instance, m.ObservedAt, "2026-12-15T09:59:01Z", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.AttemptState, m.ObservedAt, m.LastAttemptAt = tc.state, tc.observed, tc.attempt
			result := Transfer(m, tc.instance, now)
			if result.LastTransferAt != tc.wantTransfer || result.LastSuccessAt != tc.wantSnapshot {
				t.Fatalf("got %+v, want transfer %q and snapshot %q", result, tc.wantTransfer, tc.wantSnapshot)
			}
		})
	}
}
func TestBackupStatusRestoreKeepsIndependentProof(t *testing.T) {
	const instance = "instance_00000000000000000000000000000001"
	const old = "2026-12-15T08:00:00Z"
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	proof := RestoreProof{Version: 2, InstanceID: instance, AttemptID: "00000000000000000000000000000011", CustodyAcquiredAt: "2026-12-15T09:55:00Z", AttemptDeadlineAt: "2026-12-15T10:01:00Z", ObservedAt: "2026-12-15T09:56:00Z", LastAttemptAt: "2026-12-15T09:55:00Z", State: "running", LastSuccessAt: old, BundleBytes: 42}
	if row := Restore(proof, instance, now); row.State != "running" || row.LastSuccessAt != old {
		t.Fatalf("running: %+v", row)
	}
	if row := Restore(proof, instance, now.Add(time.Minute)); row.State != "unknown" || row.LastSuccessAt != old {
		t.Fatalf("stale: %+v", row)
	}
	proof.State, proof.CompletedAt = "failed", proof.ObservedAt
	if row := Restore(proof, instance, now); row.State != "failed" || row.LastSuccessAt != old {
		t.Fatalf("failed: %+v", row)
	}
	proof.State, proof.LastSuccessAt = "succeeded", proof.CompletedAt
	row := Restore(proof, instance, now)
	if row.State != "healthy" || row.LastSuccessAt != proof.CompletedAt {
		t.Fatalf("succeeded: %+v", row)
	}
	bytes, err := json.Marshal(row)
	if err != nil || strings.Contains(string(bytes), proof.AttemptID) || strings.Contains(string(bytes), "bundle_bytes") {
		t.Fatalf("projection: %s, %v", bytes, err)
	}
	if row := Restore(proof, "foreign", now); row.LastSuccessAt != "" {
		t.Fatalf("foreign: %+v", row)
	}
	if row := Restore(proof, instance, now.Add(-5*time.Minute)); row.LastSuccessAt != "" {
		t.Fatalf("future: %+v", row)
	}
}
