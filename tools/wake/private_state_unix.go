//go:build unix

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// preparePrivateWakeDirectory validates the pathname from its root before
// creating any missing components. A sticky ancestor is safe only when its
// owner and the owner of each child are trusted; the journal directory itself
// must be private and owned by the helper account.
func preparePrivateWakeDirectory(base string) (string, error) {
	return inspectPrivateWakeDirectory(base, true)
}

// A candidate trial uses the same path safety checks without creating any
// missing components. The real helper repeats those checks when it starts.
func verifyPrivateWakeDirectory(base string) error {
	_, err := inspectPrivateWakeDirectory(base, false)
	return err
}

func inspectPrivateWakeDirectory(base string, create bool) (string, error) {
	if !filepath.IsAbs(base) {
		return "", errors.New("host wake state base must be absolute")
	}
	dir := filepath.Join(base, "fc-wake")
	var chain []string
	for current := dir; ; current = filepath.Dir(current) {
		if len(chain) == 128 {
			return "", errors.New("host wake state directory has too many ancestors")
		}
		chain = append(chain, current)
		if filepath.Dir(current) == current {
			break
		}
	}
	uid := uint32(os.Geteuid())
	for i := len(chain) - 1; i >= 0; i-- {
		path := chain[i]
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if !create {
				continue // A missing component is not an existing unsafe component.
			}
			if err = os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
			info, err = os.Lstat(path)
		}
		if err != nil {
			return "", err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || !info.IsDir() || (stat.Uid != uid && stat.Uid != 0) {
			return "", errors.New("host wake state requires directories owned by this account or root without symlink components; select a private state location")
		}
		mode := info.Mode()
		if i == 0 {
			if stat.Uid != uid || mode.Perm() != 0700 {
				return "", errors.New("host wake state directory must be owned by this account with permissions 0700")
			}
		} else if mode.Perm()&0022 != 0 && mode&os.ModeSticky == 0 {
			return "", errors.New("host wake state has a writable ancestor not protected by sticky bit; select a private state location")
		}
	}
	return dir, nil
}
