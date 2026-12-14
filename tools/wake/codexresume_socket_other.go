//go:build !unix

package main

import (
	"errors"
	"os"
)

func resolveManagedCodexSocket(string, os.FileInfo) (string, error) {
	return "", errors.New("Codex control path is not a local socket")
}
