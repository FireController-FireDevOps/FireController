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
	// Capture the running image before reading configuration.
	updates := newSelfUpdate()
	return runWithUpdate(ctx, file, name, updates, updates.start)
}

func runWithUpdate(ctx context.Context, file, name string, updates *selfUpdate, startTrial func(context.Context, string) error) error {
	host, hostErr := os.Hostname()
	host = strings.ToLower(host)
	cfg, configErr := profile.LoadBinding(file, name)
	key := wakeHelperKey(cfg.Context.InstanceID, cfg.Context.ProjectID, host)
	var path string
	if hostErr != nil || configErr != nil {
		// There is no trusted project binding to lock. Still count genuine
		// configuration failures against the stable launcher selection.
		key = unboundWakeHelperKey(file, name, host)
	} else {
		if err := ctx.Err(); err != nil {
			return err
		}
		base, err := wakeStateBase()
		if err != nil {
			return err
		}
		dir, err := preparePrivateWakeDirectory(base)
		if err != nil {
			return err
		}
		// A locally validated binding supplies the same consumer key as
		// the instance-verified client. Acquire its exclusive ownership
		// before counting a trial start (or connecting). Manager profile
		// and credential changes do not make another consumer.
		path = filepath.Join(dir, key+".json")
		closeLock, err := lockState(path + ".lock")
		if err != nil {
			return err
		}
		// Keep custody through trial rollback and self-update. A successful
		// exec closes the lock's close-on-exec file descriptor; on failed
		// exec it remains held until this process exits.
		defer closeLock()
	}
	// Count the live start before a connection failure can stop the trial.
	if err := startTrial(ctx, key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if hostErr != nil {
		return hostErr
	}
	if configErr != nil {
		return configErr
	}
	bind, cancel := context.WithTimeout(ctx, 15*time.Second)
	fc, err := client.New(bind, cfg)
	cancel()
	if err != nil {
		return err
	}
	defer fc.Close()
	id := fc.Identity()
	if id.InstanceID != cfg.Context.InstanceID || id.ProjectID != cfg.Context.ProjectID {
		return errors.New("host wake connection does not match the locked project")
	}
	if e := ensureWakeJournalParentDurable(path, syncWakeDirectory); e != nil {
		return e
	}
	state, e := readState(path)
	if e != nil {
		return e
	}
	go updates.run(ctx)
	return followWithConnection(ctx, fc, host, path, &state, codexQueueWake, newWakeReconnectTimer, &updates.connection)
}

// Use the same stable identity for startup trial counts and the consumer lock.
// Manager profile/worker/credential changes do not create another consumer.
func wakeHelperKey(instance, project, host string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(instance+"\x00"+project+"\x00"+host)))
}

// When the local binding itself is unreadable there is no project identity to
// trust. Keep failures scoped to a stable launcher selection rather than the
// whole installation; no profile path or name is written to the trial journal.
func unboundWakeHelperKey(file, name, host string) string {
	if absolute, err := filepath.Abs(file); err == nil {
		file = absolute
	}
	return wakeHelperKey("unbound\x00"+filepath.Clean(file), name, host)
}

var cursors *cursorStore
var codexUsageGate *usageGate

func describe(err any) string {
	var ce *client.Error
	if e, ok := err.(error); ok && errors.As(e, &ce) {
		return ce.Code + ": " + ce.Message
	}
	if pe, ok := err.(*profile.Error); ok {
		return pe.Code + ": " + pe.Message
	}
	return fmt.Sprint(err)
}

type hostWakeProjectClient interface {
	ListProjects(context.Context, bool, client.PageOptions) (client.ProjectList, error)
}

// listHostWakeProjects reads every active project the login can see.
func listHostWakeProjects(ctx context.Context, c hostWakeProjectClient) ([]client.ProjectSummary, error) {
	var projects []client.ProjectSummary
	cursor := ""
	for range 100 {
		call, cancel := context.WithTimeout(ctx, 30*time.Second)
		page, err := c.ListProjects(call, false, client.PageOptions{Limit: 100, Cursor: cursor})
		cancel()
		if err != nil {
			return nil, err
		}
		projects = append(projects, page.Items...)
		if !page.HasMore {
			return projects, nil
		}
		if page.Cursor == "" || page.Cursor == cursor {
			return nil, errors.New("project list did not advance")
		}
		cursor = page.Cursor
	}
	return nil, errors.New("project list exceeded 100 pages")
}

func hostWakeWait(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
