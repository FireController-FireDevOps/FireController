package client

import "testing"

func TestCompactRouteSeverityMatchesDetailContract(t *testing.T) {
	for _, tc := range []struct {
		name, severity, reason string
		want                   bool
	}{
		{"legacy empty pair", "", "", true},
		{"known severity", "low", "", true},
		{"known severity with reason", "high", "Synthetic reason", true},
		{"unknown severity", "bogus", "", false},
		{"reason without severity", "", "Synthetic reason", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := ReviewFindingRoute{
				ID:             "review_route_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Revision:       1,
				State:          "active",
				Disposition:    "unadjudicated",
				Severity:       tc.severity,
				SeverityReason: tc.reason,
			}
			if got := validCompactFindingRoute(route); got != tc.want {
				t.Fatalf("compact route valid = %t, want %t", got, tc.want)
			}
			finding := ReviewFinding{
				SourceFindingID: "synthetic-finding",
				Title:           "Synthetic finding",
				Severity:        "low",
				Disposition:     "routed",
				Route:           &route,
			}
			if got := validReviewFinding(finding, "hosted"); got != tc.want {
				t.Fatalf("nested compact route valid = %t, want %t", got, tc.want)
			}
		})
	}
}
