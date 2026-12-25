package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
)

func TestConfigurePolicyTierExtensionIsAtomicAndLegacyReplacementClearsIt(t *testing.T) {
	f := policyFixture(t)
	ctx := t.Context()
	admin := f.scope(t, attemptProject, f.admin, true)
	key := policyTiersMetadataPrefix + attemptProject
	db := f.store.DB()
	original := policyInput(0)
	policyConfigure(t, f, admin, "legacy-policy", original)
	assertAbsent := func() {
		t.Helper()
		var value string
		if err := db.QueryRow(`SELECT value FROM metadata WHERE key=?`, key).Scan(&value); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("expected no extension, got %q, %v", value, err)
		}
	}
	assertAbsent()

	newInput := policyInput(1)
	tiers := reviewtiers.BuiltIn()
	newInput.RoundSizeTiers = &tiers
	policyConfigure(t, f, admin, "add-tiers", newInput)
	var retained, policyBody string
	if err := db.QueryRow(`SELECT value FROM metadata WHERE key=?`, key).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT body_json FROM review_policy_config WHERE project_id=? AND revision=2`, attemptProject).Scan(&policyBody); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(policyBody, "round_size_tiers") || retained != encoded(policyRevisionExtension{Revision: 2, RoundSizeTiers: &tiers}) {
		t.Fatalf("legacy row shape or extension changed: %q %q", policyBody, retained)
	}
	err := f.store.Read(ctx, admin, func(ctx context.Context, tx *sql.Tx) error {
		pin, err := readEnrollmentPolicyPin(ctx, tx, attemptProject)
		if err != nil || pin.revision != 2 || pin.tiers == nil || *pin.tiers != tiers {
			t.Fatalf("stored tier pin = %+v, %v", pin, err)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	before := policyState(t, f)
	conflicting := policyInput(2)
	conflicting.RoundSizeTiers = &tiers
	fixed := RoundDefaults{CLI: RoundBounds{Minimum: 1, Maximum: 2}, Hosted: RoundBounds{Minimum: 1, Maximum: 2}}
	conflicting.RoundDefaults = &fixed
	if _, err := f.e.ConfigurePolicy(ctx, admin, "conflicting-tiers", conflicting); err == nil {
		t.Fatal("accepted fixed and custom settings together")
	}
	invalidTiers := tiers
	invalidTiers[1].MaxFiles = invalidTiers[0].MaxFiles
	invalid := policyInput(2)
	invalid.RoundSizeTiers = &invalidTiers
	if _, err := f.e.ConfigurePolicy(ctx, admin, "invalid-tiers", invalid); err == nil {
		t.Fatal("accepted overlapping size thresholds")
	}
	if _, err := f.e.ConfigurePolicy(ctx, admin, "stale-tiers", newInput); err == nil {
		t.Fatal("accepted stale expected revision")
	}
	if got := policyState(t, f); got != before {
		t.Fatal("invalid/stale operations changed policy, receipts, or events")
	}
	if _, err := db.Exec(`CREATE TRIGGER reject_policy_tier_audit BEFORE INSERT ON events WHEN NEW.event_type='reviews.policy_configured'
		BEGIN SELECT RAISE(ABORT,'synthetic audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.ConfigurePolicy(ctx, admin, "rollback-tier-delete", policyInput(2)); err == nil {
		t.Fatal("synthetic event refusal should fail the policy write")
	}
	if _, err := db.Exec(`DROP TRIGGER reject_policy_tier_audit`); err != nil {
		t.Fatal(err)
	}
	var gotExtension string
	if err := db.QueryRow(`SELECT value FROM metadata WHERE key=?`, key).Scan(&gotExtension); err != nil || gotExtension != retained || policyState(t, f) != before {
		t.Fatal("rollback did not preserve the policy row, audit receipts, and extension atomically", err)
	}
	policyConfigure(t, f, admin, "legacy-replacement", policyInput(2))
	assertAbsent()
	if got := policyRead(t, f, attemptProject, f.reader); got.Revision != 3 {
		t.Fatalf("legacy policy revision = %d, want 3", got.Revision)
	}
}
