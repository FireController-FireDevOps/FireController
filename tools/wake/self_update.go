package main

import (
	"context"
	filebuildinfo "debug/buildinfo"
	"errors"
	"log"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/buildinfo"
	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

const (
	// selfUpdateLook is how often the helper looks at its installed file.
	selfUpdateLook = 30 * time.Second
	// selfUpdateSettle is how long a new helper must run, connected to
	// its service, before the previous one is no longer kept for it.
	selfUpdateSettle = 2 * time.Minute
)

// activity is held for reading while the helper delivers a wake, starts or
// archives a chat, or reports a problem. The helper only replaces itself when
// it can hold it alone, so an update never cuts one of those off. Wakes that
// are merely waiting keep their saved position and are picked up again.
var activity sync.RWMutex

// reached is set once any profile has connected to its service.
var reached atomic.Bool

// selfUpdate checks for new clients and moves this process to a newly
// installed helper.
type selfUpdate struct {
	installation clientupdate.Installation
	managed      bool
	executable   string
	revision     string
	started      os.FileInfo
	attempted    *os.File // pins a failed executable inode against reuse
	retryAt      time.Time
	execute      func(string, []string, []string) error
	confirm      func(context.Context, string, string) error
	trialID      string
	look         time.Duration
	settle       time.Duration
}

func newSelfUpdate() *selfUpdate {
	u := &selfUpdate{execute: executeInstalledHelper, look: selfUpdateLook, settle: selfUpdateSettle, revision: buildinfo.Current("").SourceRevision}
	executable, err := os.Executable()
	if err == nil {
		u.installation, u.executable, u.managed, err = clientupdate.LocateHelper(executable)
	}
	u.confirm = u.installation.ConfirmHelper
	if err == nil && u.managed {
		u.started, err = runningHelperFile(u.executable, u.revision)
	}
	if err != nil {
		log.Printf("client update: off for this helper: %v", err)
		u.managed = false
	}
	return u
}

// runningHelperFile identifies the running image, not whatever file the
// installer may already have renamed onto its pathname during startup.
func runningHelperFile(path, revision string) (os.FileInfo, error) {
	if runtime.GOOS == "linux" {
		if actual, err := os.Stat("/proc/self/exe"); err == nil {
			return actual, nil
		}
	}
	return installedHelperBaseline(path, revision)
}

// macOS (or Linux without procfs) has no portable running-image file handle.
func installedHelperBaseline(path, revision string) (os.FileInfo, error) {
	// Compare the revision of the actual opened installed inode.
	// An unknown baseline means a replacement must be attempted, not that
	// the installed file has already been acknowledged by this process.
	if revision == "" || revision == "unknown" {
		return nil, errors.New("running fc-wake has no source revision")
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if build, err := filebuildinfo.Read(file); err == nil {
		for _, setting := range build.Settings {
			if setting.Key == "vcs.revision" && setting.Value == revision {
				return info, nil
			}
		}
	}
	return nil, nil
}

// start counts this start against a new helper's trial and, when it kept
// stopping, continues as the previous helper.
func (u *selfUpdate) start(ctx context.Context, key string) {
	if !u.managed {
		return
	}
	restored, trialID, err := u.installation.StartHelper(ctx, u.revision, key, u.started)
	u.trialID = trialID
	if err != nil {
		log.Printf("client update: %v", err)
	}
	if restored && ctx.Err() == nil {
		log.Printf("client update: fc-wake %s kept stopping; going back to the previous one", u.revision)
		u.replace()
	}
}

func (u *selfUpdate) run(ctx context.Context) {
	defer u.closeAttempted()
	if !u.managed {
		return
	}
	go clientupdate.Watch(ctx)
	settled := time.Now().Add(u.settle)
	confirmed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(u.look):
		}
		if !confirmed && time.Now().After(settled) && reached.Load() {
			if err := u.confirm(ctx, u.revision, u.trialID); err != nil {
				log.Printf("client update: %v", err)
			} else {
				confirmed = true
			}
		}
		if ctx.Err() != nil {
			return
		}
		if u.replaced() {
			log.Printf("client update: a new fc-wake is installed; moving to it once no wake is being delivered")
			for !activity.TryLock() {
				select {
				case <-ctx.Done():
					return
				case <-time.After(50 * time.Millisecond):
				}
			}
			if ctx.Err() != nil {
				activity.Unlock()
				return
			}
			u.replace()
			// Still here: a permanent failure waits for a different file;
			// a temporary resource failure can retry after a bounded delay.
			activity.Unlock()
		}
	}
}

// replaced reports whether the installed file is no longer the one that runs.
func (u *selfUpdate) replaced() bool {
	installed, err := os.Stat(u.executable)
	return err == nil && (u.started == nil || !os.SameFile(installed, u.started) ||
		!u.retryAt.IsZero() && !time.Now().Before(u.retryAt))
}

// replace continues this process as the installed helper: the same process ID,
// arguments and environment, so the service manager sees no restart. It only
// returns when that failed.
func (u *selfUpdate) replace() {
	file, err := os.Open(u.executable)
	if err != nil {
		log.Printf("client update: the installed fc-wake could not be read: %v", err)
		return
	}
	attempted, err := file.Stat()
	if err != nil {
		file.Close()
		log.Printf("client update: the installed fc-wake could not be read: %v", err)
		return
	}
	err = u.execute(u.executable, append([]string{u.executable}, os.Args[1:]...), os.Environ())
	// Remember and pin the attempted file, not whichever replacement arrived
	// during exec. A failed open/stat must never erase the last known identity.
	// The open descriptor is close-on-exec; on failure we retain one until the
	// next attempt or shutdown, so a removed inode cannot be reused underneath
	// its cached FileInfo.
	u.closeAttempted()
	u.started, u.attempted = attempted, file
	u.retryAt = time.Time{}
	if errors.Is(err, syscall.ENOMEM) || errors.Is(err, syscall.EAGAIN) ||
		errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) {
		u.retryAt = time.Now().Add(selfUpdateLook)
	}
	log.Printf("client update: the installed fc-wake could not be started: %v", err)
}

func (u *selfUpdate) closeAttempted() {
	if u.attempted != nil {
		u.attempted.Close()
		u.attempted = nil
	}
}
