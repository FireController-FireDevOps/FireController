package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestReviewQueueChangeHelpMatchesDestinationFlags(t *testing.T) {
	for _, command := range []string{"queue-add", "queue-move", "queue-restore"} {
		t.Run(command, func(t *testing.T) {
			var out, stderr bytes.Buffer
			if status := emitReviewQueueChangeHelp(command, &out, &stderr); status != 0 {
				t.Fatalf("help failed: %d, %s", status, stderr.String())
			}
			if !strings.Contains(out.String(), "--first | --last") || strings.Contains(out.String(), "--position") {
				t.Fatalf("help did not advertise supported destination flags: %s", out.String())
			}
		})
	}
}
