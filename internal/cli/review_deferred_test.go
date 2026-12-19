package cli

import "testing"

func TestDeferredFindingsCommandAcceptsOnlyOneReadSelection(t *testing.T) {
	call, ok := parseInvocation([]string{"reviews", "deferred", "--pr", "42", "--limit=2", "--cursor", "example-page"})
	if !ok || call.reviewDeferred.PullNumber != 42 || call.reviewDeferred.Limit != 2 || call.reviewDeferred.Cursor != "example-page" {
		t.Fatal(call, ok)
	}
	for _, args := range [][]string{{"--pr", "0"}, {"--pr", "42", "--pr", "43"}, {"--limit", "101"}, {"--key", "write"}} {
		if _, ok := parseInvocation(append([]string{"reviews", "deferred"}, args...)); ok {
			t.Fatal(args)
		}
	}
}
