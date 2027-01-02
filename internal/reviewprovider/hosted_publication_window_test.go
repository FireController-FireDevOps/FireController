package reviewprovider

import (
	"testing"
	"time"
)

func TestFixedHostedAllowanceQueryIsNotReviewCommand(t *testing.T) {
	if publicationHasReviewCommand("@coderabbitai rate limit") {
		t.Fatal("fixed allowance query classified as a review command")
	}
	if !publicationHasReviewCommand("@coderabbitai full review") {
		t.Fatal("ordinary full review was not classified as a review command")
	}
}

func TestPublicationActivityRespectsOrdinaryAttributionWindow(t *testing.T) {
	opened := time.Unix(0, 0).UTC().Add(time.Minute)
	closing := opened.Add(10 * time.Second)
	for _, tc := range []struct {
		name    string
		created time.Time
		updated time.Time
		end     time.Time
		want    bool
	}{
		{"earlier activity", opened.Add(-2 * time.Second), opened.Add(-time.Second), closing, false},
		{"activity at opening", opened, opened, closing, true},
		{"earlier root edited during window", opened.Add(-time.Second), opened.Add(time.Second), closing, true},
		{"in-window root edited later", opened.Add(time.Second), closing.Add(time.Second), closing, true},
		{"activity at closing", closing, closing, closing, false},
		{"later activity", closing.Add(time.Second), closing.Add(2 * time.Second), closing, false},
		{"open-ended window", closing.Add(time.Second), closing.Add(2 * time.Second), time.Time{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := publicationActivityInWindow(tc.created, tc.updated, opened, tc.end); got != tc.want {
				t.Fatalf("activity in window = %v, want %v", got, tc.want)
			}
		})
	}
}
