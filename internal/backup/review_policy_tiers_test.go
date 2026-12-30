package backup

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
)

func TestReviewPolicyTierCanonicalBackupAndInactiveRestore(t *testing.T) {
	f := newRestoreFixture(t)
	ctx := t.Context()
	engine, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "restore-cap", Provider: "coderabbit", Account: "fixture-account", Channels: []string{"hosted"}, Fingerprint: strings.Repeat("f", 64)}})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.SetPathValue("project_id", f.project)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("X-FC-Instance", f.store.InstanceID())
	req.Header.Set("X-FC-Worker", f.worker)
	scope, err := f.store.AdminScope(req)
	if err != nil {
		t.Fatal(err)
	}
	prior, err := engine.ReadPolicy(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	tiers := reviewtiers.BuiltIn()
	tiers[1].MaxFiles = 37
	_, err = engine.ConfigurePolicy(ctx, scope, "fixture-round-tiers", reviewexec.PolicyConfiguration{ExpectedRevision: &prior.Revision, RequiredChannels: prior.Policy.RequiredChannels, MaxReviewFiles: prior.Policy.MaxReviewFiles, RoundSizeTiers: &tiers})
	if err != nil {
		t.Fatal(err)
	}
	effective, err := engine.ReadEffectivePolicy(ctx, scope)
	if err != nil || effective.RoundSizeTiers == nil || *effective.RoundSizeTiers != tiers {
		t.Fatal(effective, err)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(ctx, bundle.Path); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "inactive-tiers")
	status, err := Restore(ctx, bundle.Path, dest)
	if err != nil || status.State != "inactive" {
		t.Fatal(status, err)
	}
	db, err := openSnapshot(ctx, filepath.Join(dest, "firecontroller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := "review-policy-tiers:" + f.project
	var source, restored string
	if err := f.store.DB().QueryRow(`SELECT value FROM metadata WHERE key=?`, key).Scan(&source); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT value FROM metadata WHERE key=?`, key).Scan(&restored); err != nil || restored != source {
		t.Fatal(restored, err)
	}
	var value struct {
		Revision int64             `json:"revision"`
		Tiers    reviewtiers.Table `json:"round_size_tiers"`
	}
	if err := json.Unmarshal([]byte(restored), &value); err != nil || value.Revision != effective.Revision || value.Tiers != tiers {
		t.Fatal(value, err)
	}
	var legacy string
	if err := db.QueryRow(`SELECT body_json FROM review_policy_config WHERE project_id=? AND revision=?`, f.project, value.Revision).Scan(&legacy); err != nil || strings.Contains(legacy, "round_size_tiers") {
		t.Fatal(legacy, err)
	}
}
