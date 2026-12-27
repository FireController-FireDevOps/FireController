// fc-wake relays one managed project's committed attention to existing Codex chats.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/buildinfo"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func main() {
	profileFile := flag.String("profile-file", "", "native FireController profiles file")
	profileName := flag.String("profile", "", "project-manager profile name")
	verify := flag.Bool("verify", false, "validate the local host and any supplied legacy profile, print this build's revision, then exit")
	flag.Parse()
	if flag.NArg() != 0 || (*profileFile == "") != (*profileName == "") {
		flag.Usage()
		os.Exit(2)
	}
	if *verify {
		if err := verifyHostConfiguration(*profileFile, *profileName); err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(buildinfo.Current("")); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *profileFile == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*profileFile, *profileName); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

// A legacy helper's manager profile is supplied by its launcher, not stored
// in a discoverable wake configuration. Verify any explicitly supplied profile
// without contacting its service, and always check the local state path
// without creating directories, acquiring a lock, or starting delivery.
func verifyHostConfiguration(file, name string) error {
	if host, err := os.Hostname(); err != nil {
		return err
	} else if host == "" {
		return errors.New("host wake requires a hostname")
	}
	if (file == "") != (name == "") {
		return errors.New("host wake verification requires both profile arguments or neither")
	}
	if file != "" {
		cfg, err := profile.LoadBinding(file, name)
		if err != nil {
			return err
		}
		if cfg.Context.InstanceID == "" || cfg.Context.ProjectID == "" {
			return errors.New("host wake requires a bound instance and a single project")
		}
	}
	base, err := wakeStateBase()
	if err != nil {
		return err
	}
	return verifyPrivateWakeDirectory(base)
}

func wakeStateBase() (string, error) {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return base, nil
}

func run(file, name string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	// Only the live helper counts a start (never --verify); do so before
	// configuration or connection failures can stop a trial installation.
	updates := newSelfUpdate()
	updates.start(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	host, err := os.Hostname()
	if err != nil {
		return err
	}
	host = strings.ToLower(host)
	cfg, err := profile.LoadBinding(file, name)
	if err != nil {
		return err
	}
	bind, cancel := context.WithTimeout(ctx, 15*time.Second)
	fc, err := client.New(bind, cfg)
	cancel()
	if err != nil {
		return err
	}
	defer fc.Close()
	id := fc.Identity()
	if id.InstanceID == "" || id.ProjectID == "" {
		return errors.New("host wake requires a bound instance and a single project")
	}
	reached.Store(true)
	base, err := wakeStateBase()
	if err != nil {
		return err
	}
	dir, err := preparePrivateWakeDirectory(base)
	if err != nil {
		return err
	}
	// One consumer per instance/project/host regardless of which manager profile
	// was used. A changed bearer gets a fresh head if its signed cursor is refused.
	key := sha256.Sum256([]byte(id.InstanceID + "\x00" + id.ProjectID + "\x00" + host))
	path := filepath.Join(dir, fmt.Sprintf("%x.json", key))
	closeLock, e := lockState(path + ".lock")
	if e != nil {
		return e
	}
	defer closeLock()
	if e = ensureWakeJournalParentDurable(path, syncWakeDirectory); e != nil {
		return e
	}
	state, e := readState(path)
	if e != nil {
		return e
	}
	go updates.run(ctx)
	return follow(ctx, fc, host, path, &state, codexQueueWake)
}
