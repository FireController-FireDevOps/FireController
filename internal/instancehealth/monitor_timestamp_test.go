package instancehealth

import (
	"database/sql"
	"fmt"
	"testing"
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
