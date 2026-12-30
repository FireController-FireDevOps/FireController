package cli

import (
	"math"
	"slices"
	"testing"
)

func TestReviewDecisionCompareParserBindsExactPair(t *testing.T) {
	good := []string{"--channel", "cli", "--pr", "17", "--older-sequence", "21", "--newer-sequence", "47"}
	if got, ok := parseReviewDecisionCompare(good); !ok || got.Pull != 17 || got.Older != 21 ||
		got.Newer != 47 || got.Limit != 50 || got.historyBefore() != 48 {
		t.Fatalf("valid comparison rejected: %+v, %v", got, ok)
	}
	if got, ok := parseReviewDecisionCompare(append(slices.Clone(good), "--limit", "2")); !ok || got.Limit != 2 {
		t.Fatalf("bounded limit lost: %+v, %v", got, ok)
	}
	if got := (reviewDecisionCompareArguments{Newer: math.MaxInt64}).historyBefore(); got != 0 {
		t.Fatalf("largest sequence should read a bounded latest page: %d", got)
	}
	for _, bad := range [][]string{
		good[:6],
		append(slices.Clone(good), "--before", "15"),
		append(slices.Clone(good), "--limit", "101"),
		append(slices.Clone(good), "--pr", "19"),
		{"--channel", "cli", "--pr", "017", "--older-sequence", "1", "--newer-sequence", "2"},
		{"--channel", "hosted", "--pr", "17", "--older-sequence", "2", "--newer-sequence", "2"},
	} {
		if _, ok := parseReviewDecisionCompare(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestReviewDecisionCompareAndAuditAliasesAreDiscoveredReadCommands(t *testing.T) {
	for _, name := range []string{"decision-compare", "decision-history", "lane-diagnostic"} {
		if call, ok := parseInvocation([]string{"reviews", name, "--help"}); !ok || call.command != "help" {
			t.Fatal(name, call, ok)
		}
	}
	for name, action := range map[string]string{"decision-history": "history", "lane-diagnostic": "diagnostics"} {
		call, ok := parseInvocation([]string{"reviews", name, "--channel", "cli"})
		if !ok || call.subcommand != "scheduling" || call.reviewScheduling == nil || call.reviewScheduling.action != action || call.reviewScheduling.channel != "cli" || call.mutation != nil {
			t.Fatal(name, call, ok)
		}
	}
	call, ok := parseInvocation([]string{"reviews", "decision-compare", "--channel", "cli", "--pr", "17", "--older-sequence", "21", "--newer-sequence", "47"})
	if !ok || call.reviewDecisionCompare.Pull != 17 || call.reviewDecisionCompare.Older != 21 || call.reviewDecisionCompare.Newer != 47 || call.mutation != nil {
		t.Fatal(call, ok)
	}
}
