package cli_test

import (
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
)

func TestQueueRemoveCLIRejectsInvalidInputBeforeCredentials(t *testing.T) {
	for _, args := range [][]string{
		{"2", "--expect-config", "1", "--key", "k"},
		{"2", "--reason", "merged", "--expect-config", "1", "--key", "k"},
		{"2", "--reason", "defunct", "--first", "--expect-config", "1", "--key", "k"},
		{"2", "--reason", "defunct", "--after", "3", "--expect-config", "1", "--key", "k"},
	} {
		code, out, stderr := run(append([]string{"--profiles-file", "/missing/profiles", "reviews", "queue-remove"}, args...), map[string]string{"FC_PROFILE": "missing"})
		if code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "invalid_arguments") {
			t.Fatal(args, code, out, stderr)
		}
	}
}

func TestQueueRestoreReorderCLIRejectsInvalidInputBeforeCredentials(t *testing.T) {
	for _, args := range [][]string{
		{"queue-restore"},
		{"queue-restore", "0"},
		{"queue-restore", "2147483648"},
		{"queue-restore", "42", "--reason="},
		{"queue-restore", "42", "--reason", "superseded"},
		{"queue-restore", "42", "--order", "42,17"},
		{"queue-restore", "42", "--before", "42"},
		{"queue-restore", "42", "--first", "--last"},
		{"queue-restore", "42", "--after", "17", "--first"},
		{"queue-restore", "42", "--before", "17", "--before", "18"},
		{"queue-reorder"},
		{"queue-reorder", "42", "--order", "42,17"},
		{"queue-reorder", "--order", ""},
		{"queue-reorder", "--order", "42"},
		{"queue-reorder", "--order", "42,42"},
		{"queue-reorder", "--order", "42,0"},
		{"queue-reorder", "--order", "42,-1"},
		{"queue-reorder", "--order", "42,2147483648"},
		{"queue-reorder", "--order", "42,017"},
		{"queue-reorder", "--order", "42, 17"},
		{"queue-reorder", "--order", "42,17,"},
		{"queue-reorder", "--order", "42,17", "--order", "17,42"},
		{"queue-reorder", "--order", "42,17", "--first"},
		{"queue-reorder", "--order", "42,17", "--after", "18"},
		{"queue-reorder", "--order", "42,17", "--reason="},
		{"queue-add", "42", "--order", "42,17"},
		{"queue-move", "42", "--first", "--order", "42,17"},
		{"queue-remove", "42", "--reason", "defunct", "--order", "42,17"},
	} {
		args = append(args, "--expect-config", "1", "--key", "k")
		code, out, stderr := run(append([]string{"--profiles-file", "/missing/profiles", "reviews"}, args...), map[string]string{"FC_PROFILE": "missing"})
		if code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "invalid_arguments") {
			t.Fatal(args, code, out, stderr)
		}
	}
}
