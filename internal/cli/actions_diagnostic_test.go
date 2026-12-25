package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestActionsDiagnosticCLIReadSelectorsAndOfflineHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"--age-hours", "1", "--limit", "1"}, {"--age-hours=720", "--limit=20"}} {
		call, ok := parseInvocation(append([]string{"reviews", "actions-liveness"}, args...))
		if !ok || call.mutation != nil || call.actionsDiagnostic == nil {
			t.Fatal("diagnostic was not parsed as explicit read", call, ok)
		}
	}
	for _, args := range [][]string{{"--age-hours", "0"}, {"--age-hours", "721"}, {"--age-hours", "-1"}, {"--age-hours", "01"}, {"--age-hours", "+1"}, {"--age-hours"}, {"--age-hours", "1", "--age-hours=2"}, {"--limit", "0"}, {"--limit", "21"}, {"--limit=1", "--limit", "2"}, {"--key", "forbidden"}, {"--repository", "other/repo"}, {"--cancel"}, {"--watch"}, {"extra"}} {
		var out, diag bytes.Buffer
		code := RunContext(t.Context(), append([]string{"--profiles-file", "/missing", "reviews", "actions-liveness"}, args...), nil, &out, &diag)
		if code != ExitUsage || out.Len() != 0 || !strings.Contains(diag.String(), "invalid_arguments") {
			t.Fatal("invalid diagnostic reached profile setup", args, code, out.String(), diag.String())
		}
	}
	var out, diag bytes.Buffer
	code := RunContext(t.Context(), []string{"--profiles-file", "/missing", "reviews", "actions-liveness", "--help"}, nil, &out, &diag)
	if code != 0 || diag.Len() != 0 || !strings.Contains(out.String(), "docs/provider-observations.md") || !strings.Contains(out.String(), "capacity is unknown") || !strings.Contains(out.String(), "No cancellation") {
		t.Fatal("offline help lost diagnostic limits", code, out.String(), diag.String())
	}
}

func TestActionsDiagnosticsCLICommandBudgetIncludesIdentity(t *testing.T) {
	for _, call := range []invocation{
		{actionsDiagnostic: new(client.ActionsDiagnosticOptions)},
		{actionsRunDiagnostic: new(client.ActionsRunDiagnosticOptions)},
		{actionsJobLog: new(client.ActionsJobLogOptions)},
	} {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now()
			ctx, cancel := serviceRequestContext(t.Context(), call)
			defer cancel()
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Sub(now) != client.ActionsDiagnosticBudget+10*time.Second {
				t.Fatalf("command deadline = %v, want room for identity plus one diagnostic read", deadline.Sub(now))
			}

			parent, stop := context.WithTimeout(t.Context(), 7*time.Second)
			defer stop()
			limited, end := serviceRequestContext(parent, call)
			defer end()
			deadline, ok = limited.Deadline()
			if !ok || deadline.Sub(now) != 7*time.Second {
				t.Fatalf("command did not preserve shorter caller deadline: %v", deadline.Sub(now))
			}
		})
	}
}
