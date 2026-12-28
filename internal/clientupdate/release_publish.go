package clientupdate

import (
	"errors"
	"fmt"
	"os"
)

// publishRelease installs verified staged bytes without ever vacating an
// existing revision path. The existing target can be selected by current or
// pinned by launchers even if its contents fail verification. On an atomic
// exchange, the old invalid target becomes part of the private staging directory
// and the ordinary staged cleanup removes it. A failure (including a filesystem
// without atomic exchange support) leaves the old target untouched.
func publishRelease(source, release string) error {
	if _, err := os.Lstat(release); err == nil {
		if err := exchangeRelease(source, release); err != nil {
			return fmt.Errorf("the existing client release could not be replaced atomically: %w", err)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(source, release)
}
