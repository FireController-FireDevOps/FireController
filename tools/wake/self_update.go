package main

import (
	"context"
	"log"
	"os"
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
	execute      func(string, []string, []string) error
	confirm      func(string) error
	look         time.Duration
	settle       time.Duration
}

func newSelfUpdate() *selfUpdate {
	u := &selfUpdate{execute: syscall.Exec, look: selfUpdateLook, settle: selfUpdateSettle, revision: buildinfo.Current("").SourceRevision}
	var err error
	u.installation, u.managed, err = clientupdate.Locate()
	u.confirm = u.installation.ConfirmHelper
	if err == nil {
		u.executable, err = os.Executable()
	}
	if err == nil {
		u.started, err = os.Stat(u.executable)
	}
	if err != nil {
		log.Printf("client update: off for this helper: %v", err)
		u.managed = false
	}
	return u
}

// start counts this start against a new helper's trial and, when it kept
// stopping, continues as the previous helper.
func (u *selfUpdate) start() {
	if !u.managed {
		return
	}
	restored, err := u.installation.StartHelper(u.revision)
	if err != nil {
		log.Printf("client update: %v", err)
	}
	if restored {
		log.Printf("client update: fc-wake %s kept stopping; going back to the previous one", u.revision)
		u.replace()
	}
}

func (u *selfUpdate) run(ctx context.Context) {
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
			if err := u.confirm(u.revision); err != nil {
				log.Printf("client update: %v", err)
			} else {
				confirmed = true
			}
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
			u.replace()
			// Still here: the new file could not be started. Carry on, and try
			// again only when it changes again.
			activity.Unlock()
		}
	}
}

// replaced reports whether the installed file is no longer the one that runs.
func (u *selfUpdate) replaced() bool {
	installed, err := os.Stat(u.executable)
	return err == nil && u.started != nil && !os.SameFile(installed, u.started)
}

// replace continues this process as the installed helper: the same process ID,
// arguments and environment, so the service manager sees no restart. It only
// returns when that failed.
func (u *selfUpdate) replace() {
	attempted, err := os.Stat(u.executable)
	if err != nil {
		log.Printf("client update: the installed fc-wake could not be read: %v", err)
		return
	}
	err = u.execute(u.executable, append([]string{u.executable}, os.Args[1:]...), os.Environ())
	// Remember the attempted file, not whichever replacement arrived during
	// exec. A failed stat must never erase the last known identity either.
	u.started = attempted
	log.Printf("client update: the installed fc-wake could not be started: %v", err)
}
