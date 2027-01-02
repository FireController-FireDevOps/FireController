package reviewprovider

import (
	"encoding/json"
	"testing"
)

func TestNormalizePullClosureTimestampSyntax(t *testing.T) {
	for _, value := range []string{
		"2026-10-01T09:00:11Z",
		"2026-10-01T09:00:11.123456789Z",
		"2026-10-01T09:00:11+13:00",
		"2026-10-01T09:00:11.25-05:30",
	} {
		raw := parentFreshFixture("feature/parent")
		raw["state"], raw["merged"], raw["closed_at"] = "closed", false, value
		data, err := json.Marshal(raw)
		if err != nil {
			t.Fatal(err)
		}
		var wire githubPull
		if err := decodeProviderJSON(data, &wire); err != nil {
			t.Fatal(err)
		}
		pull, err := normalizePull(wire, 2)
		if err != nil || pull.ClosedAt != value {
			t.Errorf("closure %q: got %q, %v", value, pull.ClosedAt, err)
		}
	}
}

func TestProviderClosureSyntaxRequiresRFC3339Formatting(t *testing.T) {
	for _, value := range []string{
		"2026-10-01T9:00:11Z",
		"2026-10-01T09:00:11,5Z",
		"2026-10-01 09:00:11Z",
	} {
		if providerClosureSyntax.MatchString(value) {
			t.Errorf("unexpected RFC3339 syntax: %q", value)
		}
	}
}
