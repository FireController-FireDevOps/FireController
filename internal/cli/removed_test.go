package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/removed"
)

func TestRemovedCommandsSayTheyWereRemoved(t *testing.T) {
	for _, line := range []string{"history", "history --help", "history collect --pull 4 --key k", "import state", "import --help", "map import-preview --file x", "items list", "milestones --help",
		"help history", "help import", "help import apply", "help items", "--help milestones", "help map import-read", "--profile x help items"} {
		var stdout, stderr bytes.Buffer
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		args := strings.Fields(line)
		args = append(args, "--profiles-file", filepath.Join(t.TempDir(), "never-read"))
		if code := RunContext(ctx, args, nil, &stdout, &stderr); code != ExitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), removed.Code) {
			t.Errorf("fc %s: code=%d stdout=%s stderr=%s", line, code, &stdout, &stderr)
		}
	}
}
