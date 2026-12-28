//go:build !unix

package main

import "github.com/FireController-FireDevOps/FireController/internal/clientupdate"

func executeInstalledHelper(path string, argv, env []string) error {
	return clientupdate.ErrUnsupported
}
