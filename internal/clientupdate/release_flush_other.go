//go:build !unix

package clientupdate

import "os"

func syncStagedFile(*os.Root, string) error { return ErrUnsupported }
