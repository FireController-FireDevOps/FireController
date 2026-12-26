// fc-wake relays one managed project's committed attention to existing Codex chats.
package main

import (
	"context"
	"crypto/sha256"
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

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func main() {
	profileFile := flag.String("profile-file", "", "native FireController profiles file")
	profileName := flag.String("profile", "", "project-manager profile name")
	flag.Parse()
	if *profileFile == "" || *profileName == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*profileFile, *profileName); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func run(file, name string) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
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
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		base = filepath.Join(home, ".local", "state")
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
	return follow(ctx, fc, host, path, &state, codexQueueWake)
}
