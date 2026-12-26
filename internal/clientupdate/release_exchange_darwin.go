package clientupdate

import "golang.org/x/sys/unix"

func exchangeRelease(source, release string) error {
	return unix.RenamexNp(source, release, unix.RENAME_SWAP)
}
