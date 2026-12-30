package cli

import (
	"strings"
	"testing"
)

func TestWorkStyleCommands(t *testing.T) {
	basis := strings.Repeat("a", 64)
	good := []string{"--style", "develop", "--amount", "standard", "--branch", "next", "--change", "settings.review.auto_restack=", "--change", "settings.ci.watched_branches=main,next", "--basis", basis, "--key", "k"}
	in, ok := parseLifecycle("projects work-style-set", good)
	if !ok || in.workStyle.Style != "develop" || in.workStyle.Amount != "standard" || in.workStyle.Branch != "next" || in.workStyle.Changes["settings.ci.watched_branches"] != "main,next" || len(in.workStyle.Changes) != 2 || in.key != "k" {
		t.Fatal(in, ok)
	}
	for _, extra := range [][]string{{"--change", "settings.review.auto_restack=on"}, {"--change", "no-value"}, {"--worker", "worker_1"}} {
		if _, ok := parseLifecycle("projects work-style-set", append(append([]string{}, good...), extra...)); ok {
			t.Error("accepted", extra)
		}
	}
	if _, ok := parseLifecycle("projects work-style-set", good[2:]); ok {
		t.Error("accepted no style")
	}
	if in, ok := parseLifecycle("projects work-style", []string{"--branch", "next"}); !ok || in.workStyle.Branch != "next" {
		t.Error(in, ok)
	}
}
