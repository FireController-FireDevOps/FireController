package cli

import (
	"strings"
	"testing"
)

func TestWorkStyleCommandSelection(t *testing.T) {
	args := []string{"--key", "k", "--style", "develop", "--amount", "standard", "--basis", strings.Repeat("a", 64), "--branch", "next", "--change", "settings.review.auto_restack="}
	in, ok := parseLifecycle("projects work-style-set", args)
	if !ok || in.workStyle.Branch != "next" || len(in.workStyle.Changes) != 1 {
		t.Fatal(in)
	}
	for _, more := range [][]string{{"--change", "settings.review.auto_restack=on"}, {"--worker", "worker-one"}, {"--style", "jobs"}} {
		if _, ok := parseLifecycle("projects work-style-set", append(args, more...)); ok {
			t.Fatal(more)
		}
	}
}
