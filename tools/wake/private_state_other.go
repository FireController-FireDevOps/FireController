//go:build !unix

package main

import "errors"

func preparePrivateWakeDirectory(string) (string, error) {
	return "", errors.New("host wake requires a Unix or WSL host")
}

func verifyPrivateWakeDirectory(string) error {
	return errors.New("host wake requires a Unix or WSL host")
}
