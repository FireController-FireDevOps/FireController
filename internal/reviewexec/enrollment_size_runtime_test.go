package reviewexec

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func TestProjectSizingTiersRevisionLegacyReaderAndLiveEnrollment(t *testing.T) {
	f := newAttemptFixture(t)
	for _, ensure := range []func(context.Context, *core.Store) error{reviews.EnsureSchema, EnsureEvidenceSchema, EnsureAdjudicationSchema} {
		if err := ensure(t.Context(), f.store); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	f.e, err = New(f.store, attemptCapabilities, WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	reviews.Register(mux, f.store)
	f.handler = mux
	scope := f.scope(t, attemptProject, f.admin, true)
	counts := []int64{1, 3, 4, 8, 9, 12, 13, 0}
	pulls := make([]reviews.PullInput, 0, len(counts))
	numbers := make([]int64, 0, len(counts))
	for i, count := range counts {
		n := int64(2 + 2*i)
		p := projectionPull(n)
		p.BaseSHA = strings.Repeat("b", 40)
		p.BaseRef = "main"
		if count > 0 {
			p.Diff = &reviews.PullDiff{Files: count}
		}
		pulls = append(pulls, p)
		numbers = append(numbers, n)
	}
	observed := reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: 801, Source: "exact-custom-tier-fixture", ObservedAt: "2026-01-01T00:00:00Z", Queue: pulls}
	if w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "custom-size-seen", encoded(observed)); w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	before, err := f.e.ReadEffectivePolicy(t.Context(), scope)
	if err != nil || before.EffectiveRoundDefaults.Mode != "legacy" {
		t.Fatal(before, err)
	}
	cfg := policyInput(before.Revision)
	intervals := reviewtiers.Table{{MaxFiles: 3, CLIMin: 0, CLIMax: 2, HostedMin: 0, HostedMax: 1}, {MaxFiles: 8, CLIMin: 1, CLIMax: 4, HostedMin: 1, HostedMax: 3}, {MaxFiles: 12, CLIMin: 2, CLIMax: 5, HostedMin: 2, HostedMax: 4}}
	cfg.RoundSizeTiers = &intervals
	receipt, err := f.e.ConfigurePolicy(t.Context(), scope, "custom-tiers", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if retry, err := f.e.ConfigurePolicy(t.Context(), scope, "custom-tiers", cfg); err != nil || string(retry) != string(receipt) {
		t.Fatal(err, string(retry))
	}
	if _, err := f.e.ConfigurePolicy(t.Context(), scope, "custom-tiers-stale", cfg); err == nil {
		t.Fatal("accepted stale revision")
	}
	// Pruning audit history (even this exact revision's event) cannot change configuration.
	if _, err := f.store.DB().Exec(`DELETE FROM events WHERE project_id=? AND event_type='reviews.policy_configured' AND revision=?`, attemptProject, before.Revision+1); err != nil {
		t.Fatal(err)
	}
	f.e, err = New(f.store, attemptCapabilities, WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	record, err := f.e.ReadEffectivePolicy(t.Context(), scope)
	if err != nil || record.Revision != before.Revision+1 || record.RoundSizeTiers == nil || *record.RoundSizeTiers != intervals || record.EffectiveRoundDefaults.Mode != "project_tiers" {
		t.Fatal(record, err)
	}
	// The old strict model and persisted row do not see the opt-in extension.
	var previousShape Policy
	var raw string
	if err := f.store.DB().QueryRow(`SELECT body_json FROM review_policy_config WHERE project_id=? AND revision=?`, attemptProject, record.Revision).Scan(&raw); err != nil || strictjson.Decode([]byte(raw), &previousShape) != nil || strings.Contains(raw, "round_size_tiers") {
		t.Fatal(raw, err)
	}
	legacy, err := f.e.ReadPolicy(t.Context(), scope)
	if b, _ := json.Marshal(legacy); err != nil || strings.Contains(string(b), "round_size_tiers") || strings.Contains(string(b), "effective_round_defaults") {
		t.Fatal(string(b), err)
	}
	if _, err := f.e.Configure(t.Context(), scope, "custom-enrollment", enrollmentConfiguration(0, numbers, []string{"cli", "hosted"})); err != nil {
		t.Fatal(err)
	}
	for i, n := range numbers {
		wantCLI := []RoundBounds{{0, 2}, {0, 2}, {1, 4}, {1, 4}, {2, 5}, {2, 5}, {2, 6}, {2, 6}}
		wantHosted := []RoundBounds{{0, 1}, {0, 1}, {1, 3}, {1, 3}, {2, 4}, {2, 4}, {2, 3}, {2, 3}}
		expected := RoundDefaults{CLI: wantCLI[i], Hosted: wantHosted[i]}
		for lane, bounds := range map[string]RoundBounds{"cli": expected.CLI, "hosted": expected.Hosted} {
			got := roundRead(t, f, n, lane)
			if got.Minimum != bounds.Minimum || got.Maximum != bounds.Maximum || got.Taper != roundTaper(lane) {
				t.Fatal(n, lane, got, bounds)
			}
		}
	}
	// An old writer would append the legacy policy row without knowing the extension.
	if _, err := f.store.DB().Exec(`INSERT INTO review_policy_config(project_id,revision,body_json,actor_id,created_at) SELECT project_id,revision+1,body_json,actor_id,created_at FROM review_policy_config WHERE project_id=? AND revision=?`, attemptProject, record.Revision); err != nil {
		t.Fatal(err)
	}
	rolled, err := f.e.ReadEffectivePolicy(t.Context(), scope)
	if err != nil || rolled.RoundSizeTiers != nil || rolled.EffectiveRoundDefaults.Mode != "legacy" {
		t.Fatal(rolled, err)
	}
	next := policyInput(rolled.Revision)
	next.RoundDefaults = &RoundDefaults{Hosted: RoundBounds{1, 4}, CLI: RoundBounds{1, 4}}
	if _, err := f.e.ConfigurePolicy(t.Context(), scope, "replace-with-flat", next); err != nil {
		t.Fatal(err)
	}
	latest, err := f.e.ReadEffectivePolicy(t.Context(), scope)
	if err != nil || latest.RoundSizeTiers != nil || latest.EffectiveRoundDefaults.Mode != "fixed" || latest.EffectiveRoundDefaults.Fallback != *next.RoundDefaults {
		t.Fatal(latest, err)
	}
	if got := roundRead(t, f, 2, "cli"); got.Maximum != 2 {
		t.Fatal("rewrote existing hold", got)
	}
}
