//go:build !unix

package clientupdate

import "os"

func openLocalArchive(string) (*os.File, error) { return nil, ErrUnsupported }
