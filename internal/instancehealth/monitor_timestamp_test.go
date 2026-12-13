package instancehealth

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFixedReviewTimestampKeepsUTCNanosecondPrecision(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	query := "SELECT " + fmt.Sprintf(fixedReviewTimestampSQL, "?1")
	for _, tc := range []struct{ input, fixed string }{
		{"2026-05-18T11:45:42Z", "2026-05-18T11:45:42.000000000Z"},
		{"2026-05-18T11:45:42.6Z", "2026-05-18T11:45:42.600000000Z"},
		{"2026-05-18T11:45:42.599999999Z", "2026-05-18T11:45:42.599999999Z"},
	} {
		var got string
		if err := db.QueryRowContext(t.Context(), query, tc.input).Scan(&got); err != nil || got != tc.fixed {
			t.Fatalf("normalize %q: %q, want %q, err %v", tc.input, got, tc.fixed, err)
		}
	}
}

func TestPushTitleRetainsEpisodeIDWithinMaximumBytes(t *testing.T) {
	for _, prefix := range []string{"FireController critical: ", "FireController cleared: "} {
		for _, subject := range []string{strings.Repeat("s", 160), strings.Repeat("\u00e9", 80)} {
			id := "health_issue_" + strings.Repeat("a", 32)
			got := eventPushTitle(prefix, Issue{Kind: "controller_fault", Subject: subject, ID: id})
			if !strings.HasPrefix(got, prefix+"controller_fault:") || !strings.HasSuffix(got, " ("+id+")") || len(got) > pushTitleLimit || !utf8.ValidString(got) {
				t.Fatalf("title lost episode identity or exceeded bound: %q", got)
			}
		}
	}
}
