package reviewexec

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
)

func TestEnrollmentPolicyTierRevisionReadback(t *testing.T) {
	table := reviewtiers.BuiltIn()
	body, err := json.Marshal(table)
	if err != nil {
		t.Fatal(err)
	}
	exact := `{"revision":4,"round_size_tiers":` + string(body) + `}`
	record := PolicyRecord{ProjectID: "project", Revision: 4}
	for _, test := range []struct {
		name, body string
		fixed      bool
		found      bool
		invalid    bool
	}{
		{name: "exact valid extension", body: exact, found: true},
		{name: "superseded extension", body: strings.Replace(exact, `"revision":4`, `"revision":3`, 1)},
		{name: "future extension refused", body: strings.Replace(exact, `"revision":4`, `"revision":5`, 1), invalid: true},
		{name: "fixed defaults conflict", body: exact, fixed: true, invalid: true},
		{name: "missing tiers field", body: `{"revision":4}`, invalid: true},
		{name: "sentinel not a row", body: `{"revision":0,"round_size_tiers":` + string(body) + `}`, invalid: true},
		{name: "malformed tier table", body: `{"revision":4,"round_size_tiers":[]}`, invalid: true},
		{name: "oversize extension", body: exact + strings.Repeat(" ", 4096), invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			policy := record
			if test.fixed {
				policy.Policy.RoundDefaults = &RoundDefaults{}
			}
			got, err := decodeEnrollmentPolicyTiers(policy, test.body)
			if (err != nil) != test.invalid || (got != nil) != test.found || (got != nil && *got != table) {
				t.Fatalf("got %v, %v; want valid table %t, error %t", got, err, test.found, test.invalid)
			}
		})
	}
}

func TestMatchingEnrollmentTierUsesOnlyBoundedObservedSize(t *testing.T) {
	table := reviewtiers.BuiltIn()
	table[2].MaxFiles = 200
	for files, want := range map[int64]int64{0: 0, 1: 10, 10: 10, 11: 40, 40: 40, 41: 200, 100: 200, 101: 0, 200: 0} {
		tier := matchingEnrollmentTier(&table, files)
		if tier == nil && want == 0 || tier != nil && tier.MaxFiles == want {
			continue
		}
		t.Fatalf("files %d got %v, want tier %d", files, tier, want)
	}
	if tier := matchingEnrollmentTier(nil, 10); tier != nil {
		t.Fatalf("absent policy returned %v", tier)
	}
}
