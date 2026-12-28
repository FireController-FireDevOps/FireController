package main

import (
	"context"
	filebuildinfo "debug/buildinfo"
	"errors"
	"fmt"
	"log"
	"os"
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

// selfUpdate checks for new clients and moves this process to a newly
// installed helper.
type selfUpdate struct {
	installation clientupdate.Installation
	managed      bool
	executable   string
	revision     string
	running      os.FileInfo // authoritative process image, never inferred from path
	started      os.FileInfo // observation used only to detect replacement
	attempted    *os.File    // pins a failed executable inode against reuse
	retryAt      time.Time
	execute      func(string, []string, []string) error
	confirm      func(context.Context, string, string) error
	trialID      string
	look         time.Duration
	settle       time.Duration
	connection   wakeConnection
}

func newSelfUpdate() *selfUpdate {
	executable, err := os.Executable()
	return selfUpdateFromExecutable(executable, err)
}

func selfUpdateFromExecutable(executable string, err error) *selfUpdate {
	u := &selfUpdate{execute: executeInstalledHelper, look: selfUpdateLook, settle: selfUpdateSettle, revision: buildinfo.Current("").SourceRevision}
	// The managed launch path must come from the platform, not argv or the
	// default installation directory. On Linux, losing /proc/self/exe
	// before path discovery disables updates, even if a candidate exists.
	if err == nil {
		u.installation, u.executable, u.managed, err = clientupdate.LocateHelper(executable)
	}
	u.confirm = u.installation.ConfirmHelper
	if err == nil && u.managed {
		u.running, u.started, err = helperFileIdentity(clientupdate.RunningHelperIdentity, func() (os.FileInfo, error) { return installedHelperBaseline(u.executable, u.revision) })
	}
	if err != nil {
		log.Printf("client update: off for this helper: %v", err)
		u.managed = false
	}
	return u
}

// A revision-matched installed inode can avoid repeatedly execing the same
// pathname when the platform cannot prove the running file. It must never be
// passed as running identity or used to earn a startup trial receipt.
func helperFileIdentity(identify, observe func() (os.FileInfo, error)) (running, observed os.FileInfo, err error) {
	running, identityErr := identify()
	if identityErr == nil && running != nil {
		return running, running, nil
	}
	log.Printf("client update: automatic wake-helper trial unavailable: %v", identityErr)
	observed, err = observe()
	return nil, observed, err
}

// When the platform supplied the executable path but not its running inode
// (for example, on macOS), observe the installed path without claiming proof
// of the running image.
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
func (u *selfUpdate) start(ctx context.Context, key string) error {
	return u.startTrial(ctx, key, u.installation.StartHelper)
}

func (u *selfUpdate) startTrial(ctx context.Context, key string, begin func(context.Context, string, string, os.FileInfo) (bool, string, error)) error {
	if !u.managed {
		return nil
	}
	restored, trialID, err := begin(ctx, u.revision, key, u.running)
	u.trialID = trialID
	if err != nil {
		log.Printf("client update: %v", err)
	}
	if restored {
		if err := ctx.Err(); err != nil {
			return err
		}
		log.Printf("client update: fc-wake %s kept stopping; going back to the previous one", u.revision)
		// The installed previous helper is now authoritative. If exec returns,
		// this rejected process must exit rather than resume wake delivery.
		return fmt.Errorf("cannot start restored fc-wake: %w", u.replace())
	}
	return nil
}

func (u *selfUpdate) run(ctx context.Context) {
	defer u.closeAttempted()
	if !u.managed {
		return
	}
	go clientupdate.Watch(ctx)
	confirmed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(u.look):
		}
		if !confirmed && u.trialID != "" {
			if live, cancel, ok := u.connection.settlement(time.Now(), u.settle); ok {
				err := u.confirm(live, u.revision, u.trialID)
				cancel()
				if err != nil {
					log.Printf("client update: %v", err)
				} else {
					confirmed = true
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		if u.replaced() {
			log.Printf("client update: a new fc-wake is installed; moving to it once no wake is being delivered")
			if err := activity.Lock(ctx); err != nil {
				return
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
func (u *selfUpdate) replace() error {
	file, err := os.Open(u.executable)
	if err != nil {
		log.Printf("client update: the installed fc-wake could not be read: %v", err)
		return err
	}
	attempted, err := file.Stat()
	if err != nil {
		file.Close()
		log.Printf("client update: the installed fc-wake could not be read: %v", err)
		return err
	}
	err = u.execute(u.executable, append([]string{u.executable}, os.Args[1:]...), os.Environ())
	if err == nil {
		err = errors.New("exec returned without replacing process")
	}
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
	return err
}

func (u *selfUpdate) closeAttempted() {
	if u.attempted != nil {
		u.attempted.Close()
		u.attempted = nil
	}
}
