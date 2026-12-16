package instancehealth_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/benhook1013/FireController/internal/backuphealth"
	"github.com/benhook1013/FireController/internal/instancehealth"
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
