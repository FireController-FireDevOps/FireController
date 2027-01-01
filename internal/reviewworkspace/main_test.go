package reviewworkspace

import (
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
