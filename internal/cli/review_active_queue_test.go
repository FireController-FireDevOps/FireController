package cli

import (
	"testing"
)

func TestCLIActiveQueueLocalContract(t *testing.T) {

	p, ok := parseReviewActiveQueue([]string{"--active", "--cursor", "next", "--limit=100"})
	if !ok || p.Limit != 100 || p.Cursor != "next" {
		t.Fatal(p, ok)
	}
	for _, args := range [][]string{{"--active", "--active"}, {"--active=true"}, {"--limit=5"}, {"--active", "--cursor=  "}, {"--active", "--limit=101"}} {
		if _, ok := parseReviewActiveQueue(args); ok {
			t.Fatal("accepted", args)
		}
	}
}
