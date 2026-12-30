// Package backupphase coordinates cooperating backup storage producers.
package backupphase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
)

var ErrInvalid = errors.New("invalid backup storage phase lease")

var ErrCancelledByDeploy = errors.New("backup cancelled by deploy")

// CancelledByDeploy is a terminal, non-failure attempt state.
const CancelledByDeploy = "cancelled_by_deploy"

// ownerTrusted is replaced only by tests that simulate another owner.
var ownerTrusted = trustedParentOwner

// ErrBusy means a nonblocking acquisition found an existing lease holder.
var ErrBusy = errors.New("backup storage phase lease is busy")

// Acquire requires a preprovisioned, private regular file. It never creates,
// removes or replaces the lock inode; recovery must retain this independent file.
// Callers hold no provider or filesystem mutation locks while waiting.
func Acquire(ctx context.Context, path string) (func(), error) {
	return acquire(ctx, path, true)
}

// TryAcquire attempts the same guarded lease once without waiting.
func TryAcquire(ctx context.Context, path string) (func(), error) {
	return acquire(ctx, path, false)
}

// ValidatePath applies lease configuration's lexical contract without
// accessing the filesystem. An empty path disables the optional lease.
func ValidatePath(path string) error {
	if path != "" && (!filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) > 2048 || strings.IndexFunc(path, unicode.IsControl) >= 0) {
		return ErrInvalid
	}
	return nil
}

// The lease file and its private directory may belong to one cooperating
// producer other than this process: the serving container's user shares the
// lease with a root offsite helper. Both must then have that same owner.
func safeLeaseFile(info, dir os.FileInfo) bool {
	return info.Mode().IsRegular() && (ownerTrusted(info) || sameOwner(info, dir)) &&
		(runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0)
}

func acquire(ctx context.Context, path string, block bool) (func(), error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if path == "" {
		return func() {}, nil
	}
	f, valid, err := openLease(path)
	if err != nil {
		return nil, err
	}
	wait, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	for {
		if err := wait.Err(); err != nil {
			f.Close()
			return nil, err
		}
		if err := tryLock(f); err == nil {
			if !valid() || wait.Err() != nil {
				f.Close()
				if wait.Err() != nil {
					return nil, wait.Err()
				}
				return nil, ErrInvalid
			}
			return func() { f.Close() }, nil
		} else if !busy(err) {
			f.Close()
			return nil, ErrInvalid
		}
		if !block {
			f.Close()
			return nil, ErrBusy
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-wait.Done():
			timer.Stop()
			f.Close()
			return nil, wait.Err()
		case <-timer.C:
		}
	}
}

func openLease(path string) (*os.File, func() bool, error) {
	if err := ValidatePath(path); err != nil {
		return nil, nil, err
	}
	before, err := os.Lstat(path)
	if err != nil || !safeParents(path, before) {
		return nil, nil, ErrInvalid
	}
	dir, err := os.Lstat(filepath.Dir(path))
	if err != nil || !safeLeaseFile(before, dir) {
		return nil, nil, ErrInvalid
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	valid := func() bool {
		a, e := f.Stat()
		b, e2 := os.Lstat(path)
		d, e3 := os.Lstat(filepath.Dir(path))
		return e == nil && e2 == nil && e3 == nil && safeParents(path, b) && safeLeaseFile(a, d) && safeLeaseFile(b, d) && os.SameFile(before, a) && os.SameFile(a, b)
	}
	if !valid() {
		f.Close()
		return nil, nil, ErrInvalid
	}
	return f, valid, nil
}

// WatchDeploy observes the Linux host's advisory cancellation request on the
// existing phase inode. Begin before waiting for custody: the offsite helper
// can already hold the generation lease while a local backup owns the phase.
func WatchDeploy(parent context.Context, path string) (context.Context, func(), error) {
	if path == "" {
		return parent, func() {}, nil
	}
	f, _, err := openLease(path)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancelCause(parent)
	check := func() {
		requested, err := deployRequested(f)
		if err != nil {
			cancel(ErrInvalid)
		} else if requested {
			cancel(ErrCancelledByDeploy)
		}
	}
	check()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer f.Close()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				check()
			}
		}
	}()
	return ctx, func() { cancel(nil); <-done }, nil
}

// Parent custody prevents an unrelated writer from replacing the shared inode
// after acquisition. On Unix, every ancestor must be owned by the effective
// user or root. Sticky system ancestors are allowed, not symlink aliases. The
// lease's own directory may instead share the lease file's owner, provided it
// is not writable by anyone else.
func safeParents(path string, file os.FileInfo) bool {
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		info, e := os.Lstat(p)
		if e != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		writable := runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0
		if p == filepath.Dir(path) && !ownerTrusted(info) && sameOwner(info, file) {
			if writable {
				return false
			}
		} else if !ownerTrusted(info) || writable && info.Mode()&os.ModeSticky == 0 {
			return false
		}
		if filepath.Dir(p) == p {
			return true
		}
	}
}

func trustedUID(uid, effective uint32) bool {
	return uid == 0 || uid == effective
}
