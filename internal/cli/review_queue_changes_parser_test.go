package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestReviewQueueCommandsParseAndExposeLocalHelp(t *testing.T) {
	for _, tc := range []struct {
		command   string
		arguments []string
	}{
		{"queue-add", []string{"42", "--review-closed", "--after", "17"}},
		{"queue-move", []string{"42", "--first"}},
		{"queue-remove", []string{"42", "--reason", "defunct"}},
		{"queue-restore", []string{"42", "--before", "17"}},
		{"queue-reorder", []string{"--order", "42,17"}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			args := append([]string{"reviews", tc.command}, tc.arguments...)
			args = append(args, "--expect-config=3", "--key=explicit-key")
			call, ok := parseInvocation(args)
			if !ok || call.reviewQueueChange == nil {
				t.Fatal("command did not parse")
			}
			change := call.reviewQueueChange
			if change.action != strings.TrimPrefix(tc.command, "queue-") || change.input.ExpectedConfigurationRevision != 3 || change.key != "explicit-key" {
				t.Fatalf("wrong action: %+v", change)
			}
			if tc.command == "queue-reorder" && !slices.Equal(change.input.Order, []int64{42, 17}) {
				t.Fatal(change.input.Order)
			}
			var out, errOut bytes.Buffer
			exit := Run([]string{"reviews", tc.command, "--help"}, nil, &out, &errOut)
			if exit != ExitSuccess || !strings.Contains(out.String(), "--expect-config N --key KEY") {
				t.Fatalf("unexpected local help: %d %s %s", exit, out.String(), errOut.String())
			}
		})
	}
	if _, ok := parseInvocation([]string{"reviews", "queue-move", "42", "--expect-config=3", "--key=k", "--first", "--review-closed"}); ok {
		t.Fatal("move accepted enrollment settings")
	}
}
