//go:build !unix

package backuphealth

import "os"

func keepOwner(*os.File, os.FileInfo) error { return nil }
