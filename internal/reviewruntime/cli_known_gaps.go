package reviewruntime

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

const maxKnownGaps = 50

// knownGapsInstructions tells the reviewer which items FireController already
// tracks for this PR, so a CLI round does not report them again.
func knownGapsInstructions(gaps []reviewexec.KnownRouteGap) string {
	if len(gaps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Known gaps recorded in FireController\n\nThese items are already recorded for this pull request: rejected, deferred, routed to another pull request, or open as tracked work. Do not report them again. Report one only if this change makes it worse or adds a new case of it.\n\n")
	for _, gap := range gaps {
		title := strings.Join(strings.Fields(gap.Title), " ")
		b.WriteString("- " + title + " (" + gap.Status + ")\n")
	}
	return b.String()
}

// knownGapsFile writes the PR's known gaps to a private temporary file for the
// CLI's extra-instructions option. It is best effort: any failure is logged
// and the review runs without it.
func (d *CLIDriver) knownGapsFile(ctx context.Context, operation reviewexec.Operation) (string, func()) {
	gaps, err := d.engine.KnownRouteGaps(ctx, operation.ProjectID, operation.PullNumber, maxKnownGaps)
	if err != nil {
		slog.WarnContext(ctx, "CLI review known gaps unavailable", "operation_id", operation.ID, "error", err)
		return "", nil
	}
	text := knownGapsInstructions(gaps)
	if text == "" {
		return "", nil
	}
	dir, err := os.MkdirTemp("", "fc-known-gaps-")
	if err != nil {
		slog.WarnContext(ctx, "CLI review known gaps file unavailable", "operation_id", operation.ID, "error", err)
		return "", nil
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "known-gaps.md")
	if err = os.WriteFile(path, []byte(text), 0o600); err != nil {
		cleanup()
		slog.WarnContext(ctx, "CLI review known gaps file unavailable", "operation_id", operation.ID, "error", err)
		return "", nil
	}
	return path, cleanup
}
