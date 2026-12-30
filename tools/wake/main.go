// Command fc-wake wakes agent chats on this machine when one of their
// FireController workers receives a message or a job ready to start.
//
// It is not a worker and holds no credential of its own. It watches every
// worker profile on this machine with its own stream, plus explicitly configured
// host projects, and wakes the chat the worker last claimed in FireController
// (worker_wake_location_claim) when that chat lives here. The wake text only
// asks the agent to read its inbox and assigned jobs. See docs/worker-wake.md.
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
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/buildinfo"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func main() {
	home, homeErr := os.UserHomeDir()
	if len(os.Args) > 1 && os.Args[1] == "-usage-reset" {
		err := homeErr
		if err == nil {
			err = editResets(home, os.Args[2:], time.Now())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("Saved expected resets on this computer.")
		return
	}

	// A status line invocation must never start the helper or read its profiles.
	if len(os.Args) > 1 && os.Args[1] == "-claude-statusline" {
		if len(os.Args) == 2 && home != "" {
			claudeStatusLine(home)
		}
		return
	}
	configPath := flag.String("config", filepath.Join(home, ".config", "firecontroller", "wake", "config.json"), "local settings (optional)")
	profilesDir := flag.String("profiles", filepath.Join(profile.ConfigDirectory(environ()), "firecontroller"), "directory holding worker profiles")
	check := flag.Bool("check", false, "validate local configuration, list workers and check managed project launch checkouts, then exit")
	testWake := flag.String("test-wake", "", "deliver one wake to the named worker's chat now, then exit")
	verify := flag.Bool("verify", false, "read the local settings and profiles, print this build's revision, then exit; a client update runs it before using a new helper")
	launch := flag.Bool("launch", false, "start one approved Codex launch, register wakes before sending its first job message, then exit")
	launchKind := flag.String("kind", "codex", "with -launch: codex (shared Codex app-server) or claude (background Claude Code session with Remote Control)")
	launchPermission := flag.String("permission-mode", "", "with -launch -kind claude: Claude Code permission mode for the session")
	launchProject := flag.String("project", "", "with -launch: project handle in project_checkouts")
	launchWorker := flag.String("worker", "", "with -launch: exact existing authorized worker ID")
	launchJob := flag.String("job", "", "with -launch: exact active assigned job ID")
	launchJobRevision := flag.Int64("job-revision", 0, "with -launch: exact active assigned job revision")
	launchRole := flag.String("model-role", "", "with -launch: model role sol or astra")
	launchOverride := flag.String("override-model", "", "with -launch: deliberately override the configured current role model")
	launchName := flag.String("name", "", "with -launch: chat title")
	launchModel := flag.String("model", "", "with the immediate-prompt -launch: model for the new chat (required); registration-first launch uses -model-role or -override-model")
	launchEffort := flag.String("effort", "", "with -launch: reasoning effort (required; not_applicable for a model without effort levels in the immediate-prompt launch)")
	launchMessage := flag.String("message-file", "", "with -launch: file holding the first message")
	flag.Parse()
	log.SetFlags(log.LstdFlags)
	if *verify {
		if err := verifyPrivateWakeDirectory(filepath.Join(home, ".local", "state")); err != nil {
			log.Fatal(err)
		}
		if err := verifyLocalConfiguration(*configPath, *profilesDir); err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(buildinfo.Current("")); err != nil {
			log.Fatal(err)
		}
		return
	}
	updates := newSelfUpdate()
	ctx := context.Background()
	if !*check && !*launch && *testWake == "" {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		// Before anything a broken new helper could stop at.
		host, _ := os.Hostname()
		release, err := startConsumer(ctx, filepath.Join(home, ".local", "state"), host, updates.start)
		if release != nil {
			defer release()
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Fatal(err)
		}
	}
	config, err := loadConfig(*configPath)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if *launch {
		if *launchWorker == "" && *launchJob == "" && *launchJobRevision == 0 && *launchRole == "" && *launchOverride == "" {
			log.Print("WARNING: legacy launch starts immediately and does not register the wake target; use exact assignment flags for verified Codex launch")
			os.Exit(runLegacyLaunch(config, *launchProject, *launchKind, *launchPermission, *launchModel, *launchEffort, *launchName, *launchMessage))
		}
		if *launchKind != "codex" || *launchPermission != "" || *launchName != "" || *launchModel != "" || *launchMessage != "" {
			log.Fatal("launch: registration-first launch currently requires Codex and exact assignment flags, with no legacy prompt or model arguments")
		}
		if err := config.discover(*profilesDir); err != nil {
			log.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		chat, err := registeredLaunch(ctx, config, *launchProject, workerspawn.Assignment{WorkerID: *launchWorker, JobID: *launchJob, Revision: *launchJobRevision}, *launchRole, *launchOverride, *launchEffort)
		cancel()
		if chat != "" {
			fmt.Println(chat)
		}
		if err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := config.discover(*profilesDir); err != nil {
		log.Fatal(err)
	}
	if *check || *testWake != "" {
		os.Exit(oneShot(config, *check, *testWake))
	}

	cursors = openCursorStore(filepath.Join(home, ".local", "state", "fc-wake", "cursors.json"))
	codexUsageGate = newUsageGate(config, cursors)
	var wg sync.WaitGroup
	go updates.run(ctx)
	if config.ClaudeUsage {
		wg.Go(func() { watchClaudeUsage(ctx, home) })
	}
	wg.Go(func() {
		codexUsageGate.watchUsage(ctx, filepath.Join(home, ".local", "state", "fc-wake", "usage.json"))
	})
	for _, w := range config.Workers {
		n := newNotifier(config, w, cursors)
		wg.Add(2)
		go func() { defer wg.Done(); listen(ctx, w, n, updates) }()
		go func() { defer wg.Done(); n.run(ctx) }()
	}
	for _, source := range config.hostWakeSources {
		wg.Add(1)
		go func() { defer wg.Done(); listenHostWake(ctx, config, source, updates) }()
	}
	if len(config.hostWakeSources) != 0 && len(config.ProjectCheckouts) != 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			watchChatRetirements(ctx, config, filepath.Join(home, ".local", "state", "fc-wake", "chat-retirements.json"))
		}()
	}
	for _, outage := range outageWatches(config, cursors) {
		wg.Add(1)
		go func() { defer wg.Done(); outage.run(ctx) }()
	}
	log.Printf("watching %d local workers and %d host wake logins as host %s", len(config.Workers), len(config.hostWakeSources), config.Host)
	wg.Wait()
}

// The lock spans trial accounting, configuration, and all listeners.
// Exec releases the descriptor. Failed exec keeps the original owner.
func startConsumer(ctx context.Context, base, host string, start func(context.Context, string) error) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := preparePrivateWakeDirectory(base)
	if err != nil {
		return nil, err
	}
	release, err := lockState(filepath.Join(dir, "consumer.lock"))
	if err != nil {
		return nil, err
	}
	if err := start(ctx, wakeHelperKey(dir, host)); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// The canonical helper serves all configured projects from one per-user state
// directory. Profile changes must not reset its startup trial accounting.
func wakeHelperKey(statePath, host string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.Clean(statePath)+"\x00"+strings.ToLower(host))))
}

func verifyLocalConfiguration(configPath, profilesDir string) error {
	config, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	return config.discover(profilesDir)
}

// cursors is the helper's saved event position per worker.
var cursors *cursorStore

// codexUsageGate holds Codex wakes while Codex is out of usage. Notifiers
// made before it is set, as in tests, never hold.
var codexUsageGate *usageGate

func environ() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
}

// oneShot connects each selected worker once to show its location or send a
// test wake. It returns the process exit code.
func oneShot(config *Config, check bool, name string) int {
	code := 0
	found := false
	for _, w := range config.Workers {
		if !check && w.name() != name {
			continue
		}
		found = true
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		location, digest, err := readWakeTarget(ctx, w, !check)
		switch {
		case err != nil:
			fmt.Printf("%-28s error: %s\n", w.name(), describe(err))
			code = 1
		case check && location.Kind == "":
			fmt.Printf("%-28s no chat claimed\n", w.name())
		case check:
			fmt.Printf("%-28s %s %s %s (claimed %s)\n", w.name(), location.Kind, location.Host, location.Target, location.ClaimedAt)
		default:
			if err := deliver(ctx, config, location, wakeText(w, digest, 0, time.Now())); err != nil {
				fmt.Printf("%s: %v\n", w.name(), err)
				code = 1
			} else {
				fmt.Printf("%s: woke %s %s\n", w.name(), location.Kind, location.Target)
			}
		}
		cancel()
	}
	if check {
		for _, source := range config.hostWakeSources {
			found = true
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			results, err := checkHostWake(ctx, config.Host, source)
			cancel()
			if err != nil {
				fmt.Printf("host wake profile %s: %s\n", source.name, describe(err))
				code = 1
				continue
			}
			ready := 0
			for handle, err := range results {
				if err != nil {
					fmt.Printf("host wake profile %s: project %s skipped: %s\n", source.name, handle, describe(err))
				} else {
					ready++
					fmt.Printf("host wake profile %s: project %s ready on %s\n", source.name, handle, config.Host)
					if config.ProjectCheckouts[handle] == "" {
						fmt.Printf("  Worker launches require %s in the wake helper config\n", projectCheckoutSetting(handle))
						code = 1
					}
				}
			}
			if ready == 0 {
				code = 1
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if usage, err := readCodexUsage(ctx); err != nil {
			fmt.Printf("codex usage: not readable, Codex wakes go as normal: %v\n", err)
		} else {
			fmt.Printf("codex usage: %s\n", usage.describe(config.CodexSpendCredits))
		}
		cancel()
		for _, outage := range outageWatches(config, nil) {
			chats, err := outage.lookup(context.Background())
			if err != nil {
				fmt.Printf("outage notice: %s\n", describe(err))
				code = 1
			}
			for _, chat := range chats {
				fmt.Printf("outage notice after %d minutes: %s %s %s\n", config.OutageMinutes, chat.Kind, chat.Host, chat.Target)
			}
		}
	}
	if !found {
		fmt.Printf("no worker profile named %q\n", name)
		return 1
	}
	return code
}

func readWakeTarget(ctx context.Context, w *Worker, withDigest bool) (client.WakeLocation, client.WakeInboxDigest, error) {
	var digest client.WakeInboxDigest
	file, name := w.profile()
	binding, perr := profile.LoadBinding(file, name)
	if perr != nil {
		return client.WakeLocation{}, digest, perr
	}
	c, err := client.New(ctx, binding)
	if err != nil {
		return client.WakeLocation{}, digest, err
	}
	defer c.Close()
	location, err := c.WakeLocation(ctx)
	if err == nil && withDigest && location.Kind != "" {
		digest, err = c.WakeInboxDigest(ctx)
	}
	return location, digest, err
}

// listen holds one worker's incoming stream for the life of the helper,
// reconnecting with backoff and checking retained inboxes for reminders.
func listen(ctx context.Context, w *Worker, n *notifier, updates *selfUpdate) {
	go n.watchInbox(ctx)
	backoff := time.Second
	fail := func(stage string, err error) {
		log.Printf("worker %s: %s: %v (retry in %s)", w.name(), stage, describe(err), backoff)
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
	// The cursor survives reconnects (network drop, sleep, service restart of
	// FireController), so events in the gap still count. It is empty only at
	// helper start or after the server asks for a resync.
	cursor := cursors.get(w.key)
	firstStart := cursor == "" && cursors.existed
	// failed holds, per profile, why it could not stream; with several
	// profiles for this worker a failure before the stream works moves on
	// to the next one.
	failed := map[string]string{}
	var reported bool
	failover := func(stage string, err error) {
		fail(stage, err)
		failed[w.name()] = stage + ": " + describe(err)
		if from, to, moved := w.rotate(); moved {
			log.Printf("WARNING: worker %s: profile %s failed (%s); trying profile %s for the same worker", w.key, from, failed[from], to)
		}
	}
	for ctx.Err() == nil {
		file, name := w.profile()
		binding, perr := profile.LoadBinding(file, name)
		if perr != nil {
			failover("profile", perr)
			continue
		}
		connectCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		c, err := client.New(connectCtx, binding)
		cancel()
		if err != nil {
			failover("connect", err)
			continue
		}
		listener, release := updates.watch(c)
		w.client.Store(c)
		streaming := false
		err = follow(ctx, w, listener, n, &cursor, firstStart, func() {
			backoff = time.Second
			if streaming {
				return
			}
			streaming = true
			delete(failed, name)
			if len(failed) > 0 && !reported {
				reported = true
				broken := make([]string, 0, len(failed))
				for profileName, why := range failed {
					broken = append(broken, profileName+" ("+why+")")
				}
				sort.Strings(broken)
				detail := fmt.Sprintf("duplicate profiles for this worker: %s failed, watching with %s. Skip or remove the broken profile in the wake config.", strings.Join(broken, ", "), name)
				log.Printf("WARNING: worker %s: %s", w.key, detail)
				if activity.RLock(ctx) == nil {
					openProblems.raise(w, "wake_failed", detail)
					activity.RUnlock()
				}
			}
		})
		release()
		// Only a successful snapshot consumes the first backlog wake.
		if cursor != "" {
			firstStart = false
		}
		w.client.Store(nil)
		c.Close()
		if ctx.Err() != nil {
			return
		}
		var ce *client.Error
		if errors.As(err, &ce) && ce.Code == "resync_required" {
			cursor = ""
		}
		if streaming {
			fail("stream", err)
		} else {
			failover("stream", err)
		}
	}
}

// follow streams one connection. Without a cursor it starts at the current
// position; only a worker's very first start turns its unread backlog into a
// single wake, so restarts and resyncs never re-wake for the same messages.
func follow(ctx context.Context, w *Worker, c *client.Client, n *notifier, cursor *string, firstStart bool, healthy func()) error {
	if *cursor == "" {
		snapCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		snap, err := c.WakeInboxSnapshot(snapCtx, client.PageOptions{Limit: client.MessageWaitMaxLimit})
		cancel()
		if err != nil {
			return err
		}
		*cursor = snap.EventCursor
		batch := wakeBatch{cursor: *cursor}
		if unread := len(snap.Inbox.Items); firstStart && unread > 0 {
			log.Printf("worker %s: %d unread at start (more: %v)", w.name(), unread, snap.Inbox.HasMore)
			batch.messages = unread
		}
		n.observe(batch)
	}
	for {
		page, err := c.WaitForWakeEvents(ctx, *cursor, client.MessageWaitMaxLimit, client.MessageWaitMaxSeconds)
		if err != nil {
			return err
		}
		healthy()
		*cursor = page.Cursor
		messages, jobs := 0, 0
		for _, item := range page.Items {
			if item.Payload.RecipientWorkerID != c.Identity().WorkerID {
				continue
			}
			switch item.Type {
			case "message.sent", "worker.resumed":
				// After a pause the inbox may hold messages that woke nobody.
				// The wake is dropped when nothing is pending.
				messages++
			case "worker.pause_requested":
				go askToPause(ctx, n.config, w, c, func(ctx context.Context) (client.WakeLocation, error) { return c.WakeLocation(ctx) })
			case "job.ready":
				// Only a job that is ready to start wakes the worker;
				// assigning parked or blocked work does not.
				jobs++
			}
		}
		if messages+jobs > 0 {
			log.Printf("worker %s: %d messages, %d jobs ready", w.name(), messages, jobs)
		}
		n.observe(wakeBatch{cursor: *cursor, messages: messages, jobs: jobs})
	}
}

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
