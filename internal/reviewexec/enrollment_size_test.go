package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestSizedEnrollmentBounds(t *testing.T) {
	legacy := RoundDefaults{Hosted: RoundBounds{2, 3}, CLI: RoundBounds{2, 6}}
	for _, tc := range []struct{ files, cli, hosted int64 }{
		{-1, 6, 3}, {0, 6, 3}, {1, 1, 1}, {10, 1, 1}, {11, 2, 1}, {40, 2, 1}, {41, 3, 2}, {100, 3, 2}, {101, 6, 3},
	} {
		got := sizedEnrollmentDefaults(legacy, tc.files)
		if got.CLI != (RoundBounds{min(legacy.CLI.Minimum, tc.cli), tc.cli}) ||
			got.Hosted != (RoundBounds{min(legacy.Hosted.Minimum, tc.hosted), tc.hosted}) {
			t.Fatalf("size %d: %+v", tc.files, got)
		}
	}
}

func TestSizedEnrollmentPersistsKnownSizeOnlyAndExplicitGrantWins(t *testing.T) {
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
	var calls = []struct{ number, files int64 }{{2, 2}, {4, 20}, {6, 42}, {8, 0}, {10, 102}, {12, 2}}
	pulls := make([]reviews.PullInput, 0, len(calls))
	for _, tc := range calls {
		p := projectionPull(tc.number)
		if tc.number != 8 {
			p.Diff = &reviews.PullDiff{Files: tc.files}
		}
		pulls = append(pulls, p)
	}
	observed := reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: 801, Source: "exact-sizing-fixture", ObservedAt: "2026-01-01T00:00:00Z", Queue: pulls}
	w := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "size-seen", encoded(observed))
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if _, err := f.e.Configure(t.Context(), scope, "initial", enrollmentConfiguration(0, []int64{2, 4}, []string{"cli", "hosted"})); err != nil {
		t.Fatal(err)
	}
	if got := roundRead(t, f, 2, "cli"); got.Minimum != 1 || got.Maximum != 1 {
		t.Fatal(got)
	}
	if got := roundRead(t, f, 4, "cli"); got.Minimum != 2 || got.Maximum != 2 {
		t.Fatal(got)
	}
	// A base-only source change leaves the existing display diff but must
	// never reuse its old exact enrollment count.
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		var pins map[int64]reviews.SourceMetadataPin
		pins, err = reviews.PinSourceMetadata(ctx, tx, attemptProject, []int64{12})
		if err != nil {
			return err
		}
		moved := projectionPull(12)
		moved.BaseSHA = strings.Repeat("c", 40)
		moved.Complete, moved.CIState, moved.Mergeability = false, "", ""
		_, e := reviews.PublishSourceMetadata(ctx, tx, scope, 801, pins, []reviews.PullInput{moved})
		return e
	}); err != nil {
		t.Fatal(err)
	}
	// #2 and #4 are already configured; change no existing control.
	old := roundRead(t, f, 2, "cli")
	key := "sized-enroll"
	maxCLI := int64(9)
	input := QueueChange{PullNumber: 6, ExpectedConfigurationRevision: 1, Rounds: map[string]QueueAddRound{"cli": {Maximum: &maxCLI}}}
	if _, err := f.e.ChangeQueue(t.Context(), scope, key, "add", input); err != nil {
		t.Fatal(err)
	}
	if got := roundRead(t, f, 6, "hosted"); got.Maximum != 2 || got.Minimum != 2 || got.Taper != roundTaper("hosted") {
		t.Fatal(got)
	}
	if got := roundRead(t, f, 6, "cli"); got.Maximum != 9 || got.Minimum != 0 || got.Taper != roundTaper("cli") {
		t.Fatal(got)
	}
	if got := roundRead(t, f, 2, "cli"); !reflect.DeepEqual(got, old) {
		t.Fatal("existing changed", got, old)
	}
	for _, n := range []int64{8, 10, 12} {
		rev := n/2 - 2
		if _, err := f.e.ChangeQueue(t.Context(), scope, fmt.Sprintf("fallback-%d", n), "add", QueueChange{PullNumber: n, ExpectedConfigurationRevision: rev}); err != nil {
			t.Fatal(err)
		}
		if got := roundRead(t, f, n, "cli"); got.Maximum != 6 || got.Minimum != 2 {
			t.Fatal(got)
		}
	}
	if _, err := f.e.ChangeQueue(t.Context(), scope, key, "add", input); err != nil {
		t.Fatal("replay failed", err)
	}
}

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
	if err != nil || before.EffectiveRoundDefaults.Mode != "product_tiers" {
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
	// Reopen a fresh store/engine on a committed database snapshot after pruning.
	reopened := attemptFixtureCopies(t, f, WithNativeProjection())(t)
	recovered, err := reopened.e.ReadEffectivePolicy(t.Context(), reopened.scope(t, attemptProject, reopened.admin, true))
	if err != nil || recovered.Revision != record.Revision || recovered.RoundSizeTiers == nil || *recovered.RoundSizeTiers != intervals {
		t.Fatal(recovered, err)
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
	if err != nil || rolled.RoundSizeTiers != nil || rolled.EffectiveRoundDefaults.Mode != "product_tiers" {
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
