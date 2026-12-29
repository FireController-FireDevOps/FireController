//go:build !unix && !windows

package backuphealth

import "os"

func keepOwner(*os.File, os.FileInfo) error { return nil }

func canPublishIn(string) bool { return true }
