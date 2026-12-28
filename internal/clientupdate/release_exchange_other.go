//go:build !linux && !darwin

package clientupdate

import "errors"

func exchangeRelease(string, string) error {
	return errors.New("atomic client release replacement is unsupported on this platform")
}
