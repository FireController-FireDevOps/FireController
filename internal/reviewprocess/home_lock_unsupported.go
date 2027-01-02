//go:build !linux && !darwin

package reviewprocess

import "os"

func acquireSharedLoginLease(string) (func(), error) {
	return nil, os.ErrInvalid
}

func makeOwnedHomeDirectoryPrivate(string) error {
	return os.ErrInvalid
}
