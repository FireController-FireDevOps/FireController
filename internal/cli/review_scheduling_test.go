package cli

import (
	"strings"
	"testing"
)

func TestReviewSchedulingCLIExplicitControlsBeforeProfile(t *testing.T) {
	for _, args := range [][]string{
		nil, {"--pr", "7"}, {"read", "--pr=7"},
		{"pause", "--pr", "7", "--expect-revision", "0", "--reason", "Preparing changes", "--key", "pause"},
		{"resume", "--pr", "7", "--expect-revision", "1", "--key", "resume"},
		{"pause", "--pr=7", "--expect-revision=0", "--key=--reason=maintenance"},
	} {
		call, ok := parseReviewScheduling(args)
		if !ok || call == nil {
			t.Fatal("supported scheduling syntax refused", args, call, ok)
		}
	}
	for _, args := range [][]string{
		{"configure", "--automatic-hosted", "true", "--key", "missing-revision"},
		{"configure", "--expect-revision", "0", "--key", "missing-explicit-bool"},
		{"configure", "--automatic-hosted", "yes", "--expect-revision", "0", "--key", "bad-bool"},
		{"configure", "--automatic-hosted", "true", "--expect-revision", "-1", "--key", "bad-revision"},
		{"--pr", "0"}, {"--pr", "07"}, {"--pr", "7", "--pr", "8"}, {"--key", "read-mutation"},
		{"pause", "--pr", "7", "--expect-revision", "0"},
		{"pause", "--pr=7", "--expect-revision=0", "--key", "--reason=maintenance"},
		{"configure", "--automatic-hosted=true", "--expect-revision=0", "--key", "--automatic-cli=true"},
		{"pause", "--pr", "7", "--expect-revision", "0", "--key", "bad-reason", "--reason", "line\nbreak"},
		{"pause", "--pr", "7", "--expect-revision", "0", "--key", "bad-reason", "--reason", strings.Repeat("x", 257)},
		{"resume", "--pr", "7", "--expect-revision", "1", "--key", "unexpected-reason", "--reason", "hidden"},
		{"configure", "--automatic-hosted", "true", "--expect-revision", "0", "--key", "foreign", "--worker", "other"},
	} {
		if _, ok := parseReviewScheduling(args); ok {
			t.Fatal("accepted invalid input", args)
		}
	}
}
