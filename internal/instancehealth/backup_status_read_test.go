package instancehealth_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestBackupHealthReadUsesExistingOperationsVisibility(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home + "/health"
	settings := map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", settings); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	calls := 0
	instancehealth.RegisterBackupHealth(f.mux, f.store, nil, func() (backuphealth.RestoreProof, error) {
		calls++
		return backuphealth.RestoreProof{}, backuphealth.ErrInvalid
	})
	mgr, reader := "synthetic-backup-home-manager", "synthetic-backup-home-reader"
	f.grant(f.home, mgr, "read", "write", "manage")
	f.grant(f.home, reader, "read")
	deny := f.do(http.MethodGet, base+"/backups", reader, "", nil)
	if deny.Code != http.StatusForbidden || calls != 0 {
		t.Fatalf("nonoperator response=%d, proof calls=%d", deny.Code, calls)
	}
	result := f.do(http.MethodGet, base+"/backups", mgr, "", nil)
	var got backuphealth.StatusView
	if result.Code != http.StatusOK || result.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(result.Body.Bytes(), &got) != nil || calls != 1 || got.Restore.State != "unknown" || got.Offsite == nil {
		t.Fatalf("authorized response=%d proof calls=%d body=%s", result.Code, calls, result.Body.String())
	}
}

func TestBackupHealthUsesOneClockAfterAllEvidenceReads(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home + "/health"
	settings := map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", settings); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}

	start := time.Date(2026, 12, 15, 9, 59, 55, 0, time.UTC)
	reported := start.Add(2 * time.Second)
	checked := start.Add(5 * time.Second)
	observed := reported.Format(time.RFC3339Nano)
	final := checked.Format(time.RFC3339Nano)
	instance := f.store.InstanceID()
	now := start
	reports := filepath.Join(f.dir, "private-reports")
	if err := os.Mkdir(reports, 0700); err != nil {
		t.Fatal(err)
	}
	mirror := filepath.Join(reports, "transfer-health.json")
	monitor := instancehealth.New(f.store, instancehealth.Config{
		Now:          func() time.Time { return now },
		OffsiteFiles: []string{mirror},
		LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			now = reported
			if err := backuphealth.WriteMirror(mirror, backuphealth.Mirror{
				Version: 1, InstanceID: instance, Label: "Archive", ObservedAt: observed,
				MaxAgeSeconds: 3600, LastSnapshotAt: observed, LastAttemptAt: observed, AttemptState: "complete",
			}); err != nil {
				t.Fatalf("stage ordinary retained transfer report: %v", err)
			}
			return backuphealth.LocalRecord{Configured: true, State: "idle", LastSnapshotAt: observed,
				SuccessInstance: instance, Interval: time.Hour, Timeout: time.Minute}, nil
		},
	})
	instancehealth.RegisterBackupHealth(f.mux, f.store, monitor, func() (backuphealth.RestoreProof, error) {
		now = checked
		return backuphealth.RestoreProof{
			Version: 2, InstanceID: instance, AttemptID: "00000000000000000000000000000001",
			State: "running", CustodyAcquiredAt: observed, LastAttemptAt: observed,
			AttemptDeadlineAt: final, ObservedAt: observed, LastSuccessAt: start.Format(time.RFC3339Nano),
		}, nil
	})
	w := f.do(http.MethodGet, base+"/backups", f.admin, "", nil)
	var got backuphealth.StatusView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	if got.CheckedAt != final || got.Local.State != "healthy" || got.Local.LastSuccessAt != observed ||
		len(got.Offsite) != 1 || got.Offsite[0].State != "healthy" || got.Offsite[0].LastTransferAt != observed ||
		got.Restore.State != "unknown" || got.Restore.Reason != "attempt_stale" || got.Restore.LastSuccessAt == "" {
		t.Fatalf("wrong shared evaluation clock or retained evidence: %+v", got)
	}
}
