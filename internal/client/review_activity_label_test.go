package client

import (
	"testing"
	"time"
)

func TestReviewActivityClientAcceptsSignedHistoricalOffsetSeconds(t *testing.T) {
	const since = "1900-01-01T00:00:00Z"
	const until = "1900-01-01T01:00:00Z"
	for _, tc := range []struct {
		zone, label, wrong string
	}{
		{"Europe/Paris", "1900-01-01T00:09:21+00:09:21", "1900-01-01T00:09:21+00:09"},
		{"America/St_Johns", "1899-12-31T20:29:08-03:30:52", "1899-12-31T20:29:08+03:30:52"}, // Standard IANA tzdata; no optional backzone.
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

func TestReviewActivityBucketLabelPreservesNegativeSubminuteSign(t *testing.T) {
	at := time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC).In(time.FixedZone("fixture-negative-subminute", -52))
	if got, want := reviewActivityBucketLabel(at), "1899-12-31T23:59:08-00:00:52"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestReviewActivityClientAcceptsStJohnsHistoricalOffset(t *testing.T) {
	const zone = "America/St_Johns" // Standard IANA tzdata; does not require backzone.
	options := ReviewActivityOptions{Since: "1900-01-01T00:00:00Z", Until: "1900-01-01T01:00:00Z", Timezone: zone}
	report := ReviewActivity{
		ProjectID: "project-one", AsOf: options.Until, Since: options.Since, Until: options.Until, Timezone: zone,
		Coverage: ReviewActivityCoverage{Basis: "current_retained_results", Limits: []string{"Retained source only."}},
		Buckets: []ReviewActivityBucket{
			{Since: options.Since, Until: options.Until, Label: "1899-12-31T20:29:08-03:30:52"},
		},
	}
	if !validReviewActivity(report, options) {
		t.Fatal("did not accept historical signed seconds with the existing UTC bounds")
	}
}
