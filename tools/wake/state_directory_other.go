//go:build !unix

package main

import "errors"

func ensureWakeJournalParentDurable(string, func(string) error) error {
	return errors.New("host wake requires a Unix or WSL host")
}

// The unsupported host path is refused by lockState before this is called.
func syncWakeDirectory(string) error {
	return errors.New("host wake requires a Unix or WSL host")
}
