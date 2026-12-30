package main

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	_ "modernc.org/sqlite"
)

// errPermanent marks a failure that a retry cannot fix, such as a session
// that is not running or a rejected token.
var errPermanent = errors.New("permanent")

func permanent(err error) bool { return errors.Is(err, errPermanent) }

// permanentStatus says a refusal will not change by trying again. A timed-out or
// rate-limited request can be retried.
func permanentStatus(status int) bool {
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

// errBusy marks a chat that cannot take a wake yet (busy, or an earlier wake
// is still waiting); the notifier keeps the attention and tries again later.
var errBusy = errors.New("busy")

// unconfirmed marks a message the chat may already have. Don't repeat it at once.
func unconfirmed(err error) bool {
	return errors.Is(err, errSteerUnknown) || errors.Is(err, errClaudeReplyUnknown)
}

// errNotStarted marks a restarted chat that has not come back yet. The wake
// waits like a busy one, but it is a failure: nothing in the chat holds it.
var errNotStarted = errors.New("chat not started")

// errUnclaimed marks a worker whose agent has not claimed a chat yet; that is
// not a failure.
var errUnclaimed = errors.New("unclaimed")

// errElsewhere marks a worker whose chat lives on another machine, or whose
// routine token this machine does not hold: another helper owns that wake.
var errElsewhere = errors.New("elsewhere")

func (c *Config) storedPrompt(target string) bool {
	_, token := c.RoutineTokens[target]
	return target != "" && !token && (slices.Contains(c.RoutineRuns, target) || slices.Contains(c.RoutineRuns, "*"))
}

// deliver wakes the chat the worker last claimed in FireController.
func deliver(ctx context.Context, config *Config, location client.WakeLocation, text string) error {
	return deliverTracked(ctx, config, location, text, nil)
}

// Only a queued wake needs a new turn. Steering joins an existing turn.
func deliverTracked(ctx context.Context, config *Config, location client.WakeLocation, text string, queuedAt *time.Time) error {
	if queuedAt != nil {
		*queuedAt = time.Time{}
	}
	switch location.Kind {
	case "":
		return fmt.Errorf("%w: the worker has not said which chat it lives in (worker_wake_location_claim)", errUnclaimed)
	case "codex", "claude":
		if !strings.EqualFold(location.Host, config.Host) {
			return fmt.Errorf("%w: chat is on %s", errElsewhere, location.Host)
		}
		if location.Kind == "codex" {
			return deliverCodex(ctx, location.Target, text, queuedAt)
		}
		return deliverClaude(ctx, location.Target, text)
	case "routine":
		if file, ok := config.RoutineTokens[location.Target]; ok {
			return deliverRoutine(ctx, location.Target, file, text)
		}
		if config.storedPrompt(location.Target) {
			return deliverRoutineRun(ctx, location.Target)
		}
		return fmt.Errorf("%w: no token or login for routine %s", errElsewhere, location.Target)
	}
	return fmt.Errorf("%w: unknown location kind %q", errPermanent, location.Kind)
}

// deliverCodex steers a busy chat on the shared Codex app-server: the text
// joins the running turn at its next step. Otherwise it queues the text on the
// thread; whichever Codex process holds the thread (CLI, desktop app or IDE
// panel) runs it as a new turn, after any running turn. A chat the shared
// app-server has unloaded is loaded there again so it runs the wake at once. lockCodexQueue serializes the check-then-queue
// below, so two workers that live in the same chat cannot both queue a wake
// at once.
var codexQueues = struct {
	sync.Mutex
	busy map[string]chan struct{}
}{busy: make(map[string]chan struct{})}

func lockCodexQueue(ctx context.Context, thread string) (func(), error) {
	for {
		codexQueues.Lock()
		if err := ctx.Err(); err != nil {
			codexQueues.Unlock()
			return nil, err
		}
		done := codexQueues.busy[thread]
		if done == nil {
			done = make(chan struct{})
			codexQueues.busy[thread] = done
			codexQueues.Unlock()
			return func() {
				codexQueues.Lock()
				delete(codexQueues.busy, thread)
				close(done)
				codexQueues.Unlock()
			}, nil
		}
		codexQueues.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-done:
		}
	}
}

func deliverCodex(ctx context.Context, thread, text string, queuedAt *time.Time) error {
	unlock, err := lockCodexQueue(ctx, thread)
	if err != nil {
		return err
	}
	defer unlock()
	err = steerCodex(ctx, codexControlSocket(), thread, text)
	if err == nil {
		log.Printf("codex: steered wake into the running turn of %s", thread)
		return nil
	}
	if errors.Is(err, errSteerUnknown) {
		return err
	}
	if !errors.Is(err, errNotSteered) {
		log.Printf("codex steer: %v", err)
	}
	if waiting, err := codexWakeWaiting(ctx, thread); err != nil {
		return fmt.Errorf("codex queue check: %w", err)
	} else if waiting {
		// The chat may have been unloaded or never opened since that wake
		// was queued: load it so the queued wake runs.
		if resumed, err := loadCodexThread(ctx, codexControlSocket(), thread); err == nil && resumed {
			log.Printf("codex: loaded idle chat %s on the shared app-server to run its queued wake", thread)
		}
		return fmt.Errorf("%w: an earlier wake is still queued for this chat", errBusy)
	}
	// The runtime may echo part of the digest in its diagnostics.
	start := time.Now()
	if err := queueCodex(ctx, thread, text); err != nil {
		return err
	}
	if queuedAt != nil {
		*queuedAt = start
	}
	// The queue is the one copy of the wake: whichever process runs it removes
	// it, so loading the chat cannot run it twice, and Codex still runs it
	// after any turn that started meanwhile.
	if resumed, err := loadCodexThread(ctx, codexControlSocket(), thread); err != nil {
		log.Printf("codex: could not load idle chat %s on the shared app-server, the wake waits for the chat to open: %v", thread, err)
	} else if resumed {
		log.Printf("codex: loaded idle chat %s on the shared app-server to run its wake", thread)
	}
	return nil
}

// queueCodex queues the wake on the thread. An archived chat is unarchived
// and queued again, so archiving a worker's chat never stops its wakes.
func queueCodex(ctx context.Context, thread, text string) error {
	out, err := wakeCommand(ctx, "codex", "queue", "--thread", thread, "--message", text).CombinedOutput()
	if err != nil && bytes.Contains(out, []byte("is archived")) {
		if uerr := wakeCommand(ctx, "codex", "unarchive", thread).Run(); uerr != nil {
			return fmt.Errorf("codex unarchive: %w", uerr)
		}
		log.Printf("codex: unarchived chat %s to deliver its wake", thread)
		out, err = wakeCommand(ctx, "codex", "queue", "--thread", thread, "--message", text).CombinedOutput()
	}
	if err != nil && bytes.Contains(out, []byte("no rollout found for thread id")) {
		return fmt.Errorf("codex queue: %w", errNoChat)
	}
	if err != nil {
		return fmt.Errorf("codex queue: %w", err)
	}
	return nil
}

// codexWakeWaiting reports whether a wake is already queued and not yet run
// for the thread, so a busy or closed chat gets one wake, not a pile.
func codexWakeWaiting(ctx context.Context, thread string) (bool, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, _ := os.UserHomeDir()
		home = filepath.Join(dir, ".codex")
	}
	path := filepath.Join(home, "queue_1.sqlite")
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		return false, err
	}
	defer db.Close()
	var n int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM queued_items WHERE thread_id=? AND instr(payload_json, '[FireController wake]') > 0`, thread).Scan(&n)
	return n > 0, err
}

type claudeRegistration struct {
	PID                 int    `json:"pid"`
	PIDDomain           string `json:"pidDomain"`
	ProcStart           string `json:"procStart"`
	SessionID           string `json:"sessionId"`
	Name                string `json:"name"`
	MessagingSocketPath string `json:"messagingSocketPath"`
	UpdatedAt           int64  `json:"updatedAt"`
	Status              string `json:"status"`
}

func claudeSessionsDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "sessions")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "sessions")
}

// findClaudeSession returns the live session with this id, with its
// messaging key. A resumed session keeps its id under a new process.
func findClaudeSession(sessionID string) (claudeRegistration, string, error) {
	dir := claudeSessionsDir()
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	var best claudeRegistration
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var r claudeRegistration
		if json.Unmarshal(data, &r) != nil || r.PID <= 0 || r.MessagingSocketPath == "" {
			continue
		}
		if r.SessionID != sessionID {
			continue
		}
		if !sessionRunning(r.PID) || replacedClaudeProcess(r) {
			continue
		}
		if r.UpdatedAt >= best.UpdatedAt {
			best = r
		}
	}
	if best.PID == 0 {
		return best, "", fmt.Errorf("%w: no running Claude Code session %s", errPermanent, sessionID)
	}
	keys, _ := filepath.Glob(filepath.Join(dir, fmt.Sprintf("%d.*.key", best.PID)))
	if len(keys) != 1 {
		return best, "", fmt.Errorf("%w: messaging key for session %d not found", errPermanent, best.PID)
	}
	key, err := os.ReadFile(keys[0])
	if err != nil {
		return best, "", err
	}
	return best, strings.TrimSpace(string(key)), nil
}

// deliverClaude sends the text to a running Claude Code session through its
// local messaging socket. The session shows it as an incoming message and runs
// it when idle; crossSessionInbound=accept in settings avoids a Deliver/Deny
// prompt in sessions that ask.
func deliverClaude(ctx context.Context, sessionID, text string) error {
	session, key, err := findClaudeSession(sessionID)
	if err != nil {
		if session.PID > 0 {
			return errors.New("claude: live session messaging key unavailable")
		}
		// A stopped background session (such as one fc-wake -launch started)
		// is resumed under its own ID with the wake as its next message, as a
		// closed Codex chat is reloaded. Other stopped sessions stay stopped.
		if job, ok := findClaudeBackgroundJob(sessionID); ok {
			return resumeClaudeBackground(ctx, job, text)
		}
		if !claudeSessionSaved(sessionID) {
			return fmt.Errorf("claude: %w", errNoChat)
		}
		return err
	}
	return sendClaudeSession(ctx, session, key, text)
}

// A failed dial or handshake cannot have sent the user frame.
var errBeforeMessage = errors.New("message not sent")

// Send only to the registration that was checked. Pause notices must never
// try to restart a session if that registration disappears.
func sendClaudeSession(ctx context.Context, session claudeRegistration, key, text string) error {
	// A busy session is woken anyway: Claude Code hands an incoming message to
	// the running turn at its next step, so the message steers that turn.
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", session.MessagingSocketPath)
	if err != nil {
		return fmt.Errorf("%w: session %d socket: %w", errBeforeMessage, session.PID, err)
	}
	defer conn.Close()
	deadline := time.Now().Add(10 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	if err := writeClaudeFrames(ctx, conn, key, text); err != nil {
		return err
	}
	// This socket can be silent on success. Check every immediate reply:
	// an auth acknowledgement can precede a rejected user message.
	if err := conn.SetReadDeadline(minTime(deadline, time.Now().Add(2*time.Second))); err != nil {
		return fmt.Errorf("%w: %w", errClaudeReplyUnknown, err)
	}
	return checkClaudeReplies(conn, session.PID)
}

func writeClaudeFrames(ctx context.Context, conn net.Conn, key, text string) error {
	// Interrupt blocked writes, but leave the reply window alone once the
	// complete message has been sent. Cancellation then must not cause a retry.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetWriteDeadline(time.Now()) })
	defer stop()
	encoder := json.NewEncoder(conn)
	write := func(frame any) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", errBeforeMessage, err)
		}
		err := encoder.Encode(frame)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	if err := write(map[string]any{"type": "auth", "token": key}); err != nil {
		return fmt.Errorf("%w: %w", errBeforeMessage, err)
	}
	return write(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}})
}

// The entire user frame was written. A failed read cannot establish whether
// the chat received it, so do not immediately repeat the message.
var errClaudeReplyUnknown = errors.New("Claude Code delivery unconfirmed")

func checkClaudeReplies(input io.Reader, pid int) error {
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), "error") {
			return fmt.Errorf("%w: Claude Code session %d rejected the wake", errPermanent, pid)
		}
	}
	if err := scanner.Err(); err != nil && !os.IsTimeout(err) {
		return fmt.Errorf("%w: %w", errClaudeReplyUnknown, err)
	}
	return nil
}

// claudeSessionSaved reports whether this machine holds a transcript for the
// session, so it existed here even when it is not running now.
func claudeSessionSaved(sessionID string) bool {
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(claudeSessionsDir()), "projects", "*", sessionID+".jsonl"))
	return len(files) > 0
}

// deliverRoutine fires a claude.ai routine pinned to a session.
func deliverRoutine(ctx context.Context, id, tokenFile, text string) error {
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("%w: routine token: %v", errPermanent, err)
	}
	body, _ := json.Marshal(map[string]string{"text": text})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/claude_code/routines/"+id+"/fire", bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	request.Header.Set("anthropic-version", "2023-06-01")
	request.Header.Set("anthropic-beta", "experimental-cc-routine-2026-04-01")
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	switch {
	case response.StatusCode == http.StatusOK:
		return nil
	case permanentStatus(response.StatusCode):
		return fmt.Errorf("%w: routine fire %d", errPermanent, response.StatusCode)
	default:
		return fmt.Errorf("routine fire %d", response.StatusCode)
	}
}

// deliverRoutineRun runs a routine with this machine's Claude Code login
// (~/.claude/.credentials.json, kept fresh by Claude Code itself). A routine
// bound to a session accepts no caller text, so the session gets the routine's
// stored prompt. The helper never refreshes the login: refreshing rotates the
// token Claude Code holds.
func deliverRoutineRun(ctx context.Context, id string) error {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	data, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		return fmt.Errorf("%w: Claude Code login: %v", errPermanent, err)
	}
	var creds struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
			ExpiresAt   int64  `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(data, &creds) != nil || creds.OAuth.AccessToken == "" {
		return fmt.Errorf("%w: no Claude Code login on this machine", errPermanent)
	}
	if creds.OAuth.ExpiresAt > 0 && time.Now().UnixMilli() >= creds.OAuth.ExpiresAt {
		return fmt.Errorf("%w: the Claude Code login on this machine has expired; start Claude Code once to refresh it", errPermanent)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/code/triggers/"+id+"/run", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	request.Header.Set("Authorization", "Bearer "+creds.OAuth.AccessToken)
	request.Header.Set("anthropic-version", "2023-06-01")
	request.Header.Set("anthropic-beta", "ccr-triggers-2026-01-30")
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	switch {
	case response.StatusCode == http.StatusOK:
		return nil
	case permanentStatus(response.StatusCode):
		return fmt.Errorf("%w: routine run %d: %s", errPermanent, response.StatusCode, reply)
	default:
		return fmt.Errorf("routine run %d: %s", response.StatusCode, reply)
	}
}

// claudeBackgroundJob is a background session's saved state
// (~/.claude/jobs/<short id>/state.json).
type claudeBackgroundJob struct {
	ShortID   string `json:"-"`
	SessionID string `json:"sessionId"`
}

func findClaudeBackgroundJob(sessionID string) (claudeBackgroundJob, bool) {
	dir := filepath.Join(filepath.Dir(claudeSessionsDir()), "jobs")
	files, _ := filepath.Glob(filepath.Join(dir, "*", "state.json"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var job claudeBackgroundJob
		if json.Unmarshal(data, &job) == nil && job.SessionID == sessionID {
			job.ShortID = filepath.Base(filepath.Dir(file))
			return job, true
		}
	}
	return claudeBackgroundJob{}, false
}

// respawnWait is how long a restarted session may take to register before it is
// restarted again.
const respawnWait = 5 * time.Minute

// respawned holds when each background session was last restarted.
var respawned sync.Map

// respawnClaude restarts the session unless a restart is still under way:
// claude respawn also restarts a running session, so repeating it could keep a
// slow one from ever starting.
func respawnClaude(ctx context.Context, shortID string) error {
	// One chat may serve several workers, so only one caller may restart it.
	now := time.Now()
	if at, loaded := respawned.LoadOrStore(shortID, now); loaded &&
		(now.Sub(at.(time.Time)) < respawnWait || !respawned.CompareAndSwap(shortID, at, now)) {
		return nil
	}
	out, err := wakeCommand(ctx, claudeBinary(), "respawn", shortID).CombinedOutput()
	if err != nil {
		if ctx.Err() == nil {
			respawned.Delete(shortID) // it said no, so nothing is starting
		}
		return fmt.Errorf("respawn Claude session %s: %v: %s", shortID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// resumeClaudeBackground restarts the stopped session under its own ID with
// its original flags (claude respawn), waits for it to register, then sends
// the wake through its messaging socket like any running session.
func resumeClaudeBackground(ctx context.Context, job claudeBackgroundJob, text string) error {
	if err := respawnClaude(ctx, job.ShortID); err != nil {
		return err
	}
	for range 30 {
		if _, _, err := findClaudeSession(job.SessionID); err == nil {
			respawned.Delete(job.ShortID)
			log.Printf("claude: restarted stopped background session %s to run its wake", job.SessionID)
			return deliverClaude(ctx, job.SessionID, text)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return fmt.Errorf("%w: restarted Claude session %s did not come back", errNotStarted, job.SessionID)
}
