package mcpadapter

import "testing"

func TestDeferredFindingsToolParsesExplicitReadBounds(t *testing.T) {
	a, err := reviewDeferredArguments([]byte(`{"pull_number":42,"limit":2,"cursor":"next-page"}`))
	if err != nil || a.reviewDeferred.PullNumber != 42 || a.reviewDeferred.Limit != 2 {
		t.Fatal(a, err)
	}
	for _, input := range []string{`{"pull_number":42,"pull_number":43}`, `{"pull_number":2147483648}`, `{"limit":101}`, `{"action":"write"}`} {
		if _, err := reviewDeferredArguments([]byte(input)); err == nil {
			t.Fatal(input)
		}
	}
}
