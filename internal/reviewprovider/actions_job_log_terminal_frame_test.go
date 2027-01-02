package reviewprovider

import (
	"fmt"
	"strings"
	"testing"
)

func TestScanTerminalJobLogExcerpt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
		body  string
		ok    bool
	}{
		{"complete", "bytes 4-8/9", "done\n", true},
		{"complete with final line at EOF", "bytes 4-7/8", "done", true},
		{"short suffix", "bytes 4-7/9", "done", false},
		{"truncated body", "bytes 4-8/9", "done", false},
		{"different start", "bytes 3-8/9", "\ndone\n", false},
		{"overlong body", "bytes 4-8/9", "done\nx", false},
		{"above cap", fmt.Sprintf("bytes 4-%d/%d", jobLogStreamLimit+4, jobLogStreamLimit+5), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := scanTerminalJobLogExcerpt(strings.NewReader(tc.body), tc.frame, 4, false)
			if tc.ok {
				if err != nil || len(got.Tail) != 1 || got.Tail[0].Text != "done" ||
					got.TotalBytes != 4+int64(len(tc.body)) || got.ResumeOffset != -1 {
					t.Fatalf("complete read: %+v, %v", got, err)
				}
			} else if err == nil || len(got.Tail) != 0 || got.TotalBytes != 0 {
				t.Fatalf("unproven read: %+v, %v", got, err)
			}
		})
	}
}
