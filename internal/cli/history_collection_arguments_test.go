package cli

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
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

func TestHistoryCLIOuterContextIncludesExplicitWaitAndIdentityBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, args := range [][]string{
			{"history", "collect", "--pulls", "47", "--key", "budget", "--wait", "30"},
			{"history", "collection", "history_collection_" + strings.Repeat("a", 32), "--wait", "30"},
		} {
			call, ok := parseInvocation(args)
			if !ok {
				t.Fatalf("invalid fixture: %v", args)
			}
			now := time.Now()
			ctx, cancel := serviceRequestContext(t.Context(), call)
			deadline, ok := ctx.Deadline()
			cancel()
			// 30 seconds of observation, five seconds of response grace,
			// and ten seconds of identity/credential recovery headroom. Enqueue also budgets writer admission.
			want := 45 * time.Second
			if args[1] == "collect" {
				want = 50 * time.Second
			}
			if !ok || deadline.Sub(now) != want {
				t.Fatalf("%s outer budget = %v (deadline set: %t), want %v", args[1], deadline.Sub(now), ok, want)
			}
			parent, stop := context.WithTimeout(t.Context(), 10*time.Second)
			ctx, cancel = serviceRequestContext(parent, call)
			deadline, ok = ctx.Deadline()
			cancel()
			stop()
			if !ok || deadline.Sub(now) != 10*time.Second {
				t.Fatalf("%s outer context did not preserve earlier caller deadline", args[1])
			}
		}
	})
}
