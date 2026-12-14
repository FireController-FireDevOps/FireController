package cli

import (
	"math"
	"strconv"
	"strings"
	"testing"
)

func TestHistoryParsePreservesOrdinaryCursorAndIncrementableRevision(t *testing.T) {
	id := "history_collection_" + strings.Repeat("a", 32)
	// A signed cursor uses URL-safe opaque segments and is never normalized.
	const cursor = "eyJwYWdlIjoyfQ.kPSY4qGJV0_mR3-9"
	page, ok := parseHistory("pages", []string{id, "--cursor", cursor})
	if !ok || page.cursor != cursor {
		t.Fatal("an ordinary opaque cursor was not preserved")
	}
	for _, action := range []string{"cancel", "resume"} {
		t.Run(action, func(t *testing.T) {
			rev := int64(math.MaxInt64 - 1)
			invocation, ok := parseHistory(action, []string{id, "--key", "ordinary-revision", "--expect-revision", strconv.FormatInt(rev, 10)})
			if !ok || invocation.revision != rev {
				t.Fatal("the highest incrementable revision was not preserved")
			}
		})
	}
}

func TestHistoryParseDistinguishesSeparateOptionFromExplicitKey(t *testing.T) {
	if _, ok := parseHistory("collect", []string{"--pulls", "47", "--key", "--wait"}); ok {
		t.Fatal("the next option was consumed as the missing key")
	}
	invocation, ok := parseHistory("collect", []string{"--pulls", "47", "--key=--wait", "--wait", "0"})
	if !ok || invocation.key != "--wait" || invocation.waitSeconds != 0 {
		t.Fatal("the explicit option-like key or wait value was not preserved")
	}
}
