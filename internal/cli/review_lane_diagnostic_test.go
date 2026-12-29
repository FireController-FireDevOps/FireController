package cli

import (
	"testing"
)

func TestLaneDiagnosticCLIReadSyntax(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		call, ok := parseReviewScheduling([]string{"diagnostics", "--channel", channel})
		if !ok || call == nil || call.action != "diagnostics" || call.channel != channel {
			t.Fatal(call, ok)
		}
	}
	for _, args := range [][]string{{}, {"--channel", "manual"}, {"--channel", "cli", "--key", "no"}, {"--channel", "cli", "--channel", "hosted"}, {"--channel", "cli", "--pr", "2"}} {
		if _, ok := parseReviewScheduling(append([]string{"diagnostics"}, args...)); ok {
			t.Fatal("invalid read accepted", args)
		}
	}
}
