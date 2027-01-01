package reviewprocess

import (
	"bytes"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// A workspace root may not pass through a symlink, and on macOS the default
// temporary directory does.
func TestMain(m *testing.M) {
	if resolved, err := filepath.EvalSymlinks(os.TempDir()); err == nil {
		_ = os.Setenv("TMPDIR", resolved)
	}
	os.Exit(m.Run())
}

// captureLogs collects the log output of one test. slog.SetDefault also points
// the standard logger at the new handler, so restore that logger as well.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return &logs
}
