package clientupdate

import "golang.org/x/sys/unix"

func exchangeRelease(source, release string) error {
	return unix.Renameat2(unix.AT_FDCWD, source, unix.AT_FDCWD, release, unix.RENAME_EXCHANGE)
}
