package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestSelectionHelpNeedsNoProfileOrConnection(t *testing.T) {
	for _, operation := range []string{"reviews start", "reviews run-read", "health"} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var out, errout bytes.Buffer
		args := append([]string{"--profiles-file", "/missing/private-profile.json"}, strings.Fields(operation)...)
		code := RunContext(ctx, append(args, "--help"), nil, &out, &errout)
		if code != ExitSuccess || errout.Len() != 0 || !strings.Contains(out.String(), operation) || out.Len() > 4096 || strings.Contains(out.String(), "private-profile") {
			t.Fatalf("%s: %d %s %s", operation, code, &out, &errout)
		}
	}
}
