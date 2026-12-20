package reviewprovider

import (
	"strings"
	"testing"
)

func TestJobLogCappedFragmentDoesNotIncreaseWholeLineMetadata(t *testing.T) {
	const limit int64 = 8
	for _, tc := range []struct {
		name, text string
		wantRows   int64
		truncated  bool
	}{
		{"fragment after complete line", "ok\nlong fragment", 1, true},
		{"first line crosses cap", "long fragment", 0, true},
		{"final line ends exactly at EOF", "ok\nfinal", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _, err := scanJobLogWithin(strings.NewReader(tc.text), 0, -1, false, false, limit)
			if err != nil || out.TotalLines != tc.wantRows || int64(len(out.Tail)) != tc.wantRows ||
				out.Truncated != tc.truncated || out.NextOffset != -1 || out.ResumeOffset != -1 {
				t.Fatalf("inconsistent retained line metadata: %+v, %v", out, err)
			}
		})
	}
}
