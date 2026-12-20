package client

import "testing"

func TestReviewActivityClientAcceptsSignedHistoricalOffsetSeconds(t *testing.T) {
	const since = "1900-01-01T00:00:00Z"
	const until = "1900-01-01T01:00:00Z"
	for _, tc := range []struct {
		zone, label, wrong string
	}{
		{"Europe/Paris", "1900-01-01T00:09:21+00:09:21", "1900-01-01T00:09:21+00:09"},
		{"Africa/Accra", "1899-12-31T23:59:08-00:00:52", "1899-12-31T23:59:08+00:00:52"},
		{"UTC", "1900-01-01T00:00:00Z", "1900-01-01T00:00:00+00:00:00"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			options := ReviewActivityOptions{Since: since, Until: until, Timezone: tc.zone}
			response := ReviewActivity{
				ProjectID: "project-one", AsOf: until, Since: since, Until: until, Timezone: tc.zone,
				Coverage: ReviewActivityCoverage{Basis: "current_retained_results", Limits: []string{"Retained source only."}},
				Buckets:  []ReviewActivityBucket{{Since: since, Until: until, Label: tc.label}},
			}
			if !validReviewActivity(response, options) {
				t.Fatalf("service label %q was rejected", tc.label)
			}
			response.Buckets[0].Label = tc.wrong
			if validReviewActivity(response, options) {
				t.Fatalf("incorrect label %q was accepted", tc.wrong)
			}
			response.Buckets[0].Label = tc.label
			response.Buckets[0].Since = "1900-01-01T00:00:00+00:00"
			if validReviewActivity(response, options) {
				t.Fatal("noncanonical UTC bucket bound was accepted")
			}
		})
	}
}
