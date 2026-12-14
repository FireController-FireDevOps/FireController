//go:build !unix

package buildinfo

import "os"

func openLaunchTarget(path string) (*os.File, error) {
	return os.Open(path)
}
