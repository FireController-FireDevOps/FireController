package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// launchRequest starts a new chat on the shared Codex app-server, so a new
// worker needs no hand-made chat or paste. See tools/wake/README.md.
type launchRequest struct {
	Kind       string             // "codex" (default) or "claude"
	Permission string             // Claude Code permission mode (required for claude)
	Directory  string             // folder the chat works in; the Codex app groups chats by it
	Model      string             // required; passed to the runtime as given
	Effort     string             // required; workerspawn.EffortNotApplicable passes none
	Name       string             // chat title shown in the app
	Message    string             // first message, run at once as the chat's first turn
	Register   func(string) error // optional durable registration before first turn
}

// launchedChat is what the runtime reported: Codex returns the model and effort
// it opened the chat with, Claude Code only the session ID.
type launchedChat struct {
	ID, Model, Effort string
}

var errLaunchUnknown = errors.New("launch outcome unknown, check the existing chat before retrying")

var errLaunchSettings = errors.New("the runtime opened the chat with another model or effort than requested; no task was sent")

// launchCodex creates the chat with its settings fixed at thread start, names
// it, starts its first turn with no per-turn overrides (those would stick for
// later turns) and returns the thread ID once that turn is running. The
// app-server keeps running the turn after this client disconnects.
func launchCodex(ctx context.Context, socket string, req launchRequest) (launchedChat, error) {
	if strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.Name) == "" {
		return launchedChat{}, errors.New("launch needs a -name and a first message")
	}
	if _, err := os.Stat(socket); err != nil {
		return launchedChat{}, fmt.Errorf("no shared Codex app-server at %s (codex app-server daemon)", socket)
	}
	rpc, err := dialAppServer(ctx, socket)
	if err != nil {
		return launchedChat{}, err
	}
	defer rpc.Close()
	return launchCodexRPC(rpc, req)
}

func launchCodexRPC(rpc *appServerRPC, req launchRequest) (launchedChat, error) {
	params := map[string]any{"cwd": req.Directory, "threadSource": "user", "model": req.Model}
	effort := req.Effort
	if effort == workerspawn.EffortNotApplicable {
		effort = ""
	} else {
		params["config"] = map[string]any{"model_reasoning_effort": effort}
	}
	var started struct {
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoningEffort"`
		Thread          struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := rpc.call("thread/start", params, &started); err != nil {
		return launchedChat{}, err
	}
	thread := launchedChat{ID: started.Thread.ID, Model: started.Model, Effort: started.ReasoningEffort}
	if thread.ID == "" {
		return launchedChat{}, errors.New("thread/start returned no thread")
	}
	if err := rpc.call("thread/name/set", map[string]any{"threadId": thread.ID, "name": req.Name}, nil); err != nil {
		return thread, err
	}
	if started.Model != req.Model || started.ReasoningEffort != effort {
		return thread, errLaunchSettings
	}
	if req.Register != nil {
		if err := req.Register(thread.ID); err != nil {
			return thread, err
		}
	}
	var turn struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	input := []map[string]any{{"type": "text", "text": strings.ReplaceAll(req.Message, workerspawn.ChatIDPlaceholder, thread.ID)}}
	if err := rpc.call("turn/start", map[string]any{"threadId": thread.ID, "input": input}, &turn); err != nil {
		var refused *rpcRejection
		if errors.As(err, &refused) {
			return thread, err
		}
		return thread, fmt.Errorf("%w: %w", errLaunchUnknown, err)
	}
	if !workerspawn.Token(turn.Turn.ID, 128) {
		return thread, fmt.Errorf("%w: turn/start did not confirm an actual turn ID", errLaunchUnknown)
	}
	return thread, nil
}

// launchClaude starts a background Claude Code session with Remote Control on,
// so it shows in claude.ai/code and the Claude app and stays reachable for
// wakes through its messaging socket. Model, effort and permission mode are
// fixed at start; the first message runs at once.
func launchClaude(ctx context.Context, req launchRequest) (launchedChat, error) {
	if req.Register != nil {
		return launchedChat{}, errors.New("Claude background launch cannot register a chat before its first prompt")
	}
	if strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.Name) == "" || req.Permission == "" {
		return launchedChat{}, errors.New("a Claude launch needs a -name, -permission-mode and a first message")
	}
	args := []string{"--bg", "-n", req.Name, "--remote-control", "--permission-mode", req.Permission, "--model", req.Model}
	if req.Effort != workerspawn.EffortNotApplicable {
		args = append(args, "--effort", req.Effort)
	}
	args = append(args, "--", req.Message)
	cmd := wakeCommand(ctx, claudeBinary(), args...)
	cmd.Dir = req.Directory
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.Process != nil && ctx.Err() != nil {
		return launchedChat{}, fmt.Errorf("%w: %w", errLaunchUnknown, ctx.Err())
	}
	text := strings.TrimSpace(string(out))
	// "backgrounded · <id> · <name>" on success; Claude Code refuses folders
	// whose trust prompt was never accepted.
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "backgrounded · "); ok {
			id, _, _ := strings.Cut(rest, " ")
			if err != nil {
				return launchedChat{}, fmt.Errorf("%w: Claude reported a background session before exiting with an error", errLaunchUnknown)
			}
			if id != "" {
				full := claudeSessionID(ctx, id)
				if full == "" {
					return launchedChat{}, fmt.Errorf("%w: Claude started but its full session ID is unconfirmed", errLaunchUnknown)
				}
				return launchedChat{ID: full}, nil
			}
		}
	}
	if err == nil {
		err = fmt.Errorf("%w: no session id in claude output", errLaunchUnknown)
	}
	return launchedChat{}, fmt.Errorf("%w: %s", err, text)
}

// claudeSessionID finds the full session ID behind the short one "claude --bg"
// prints. The chat claims its wakes and confirms startup with the full ID, and
// the service compares the two.
func claudeSessionID(ctx context.Context, short string) string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		out, err := wakeCommand(ctx, claudeBinary(), "agents", "--json").Output()
		if err == nil {
			if full := matchClaudeSession(out, short); full != short {
				return full
			}
		}
		select {
		case <-ctx.Done():
			return ""
		case <-time.After(250 * time.Millisecond):
		}
	}
	return ""
}

func matchClaudeSession(listing []byte, short string) string {
	var sessions []struct {
		ID        string `json:"id"`
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(listing, &sessions) == nil {
		for _, session := range sessions {
			if session.ID == short && workerspawn.Token(session.SessionID, 128) {
				return session.SessionID
			}
		}
	}
	return short
}

func projectCheckoutSetting(project string) string {
	return fmt.Sprintf("project_checkouts[%q]", project)
}

// A lost acknowledgement is neither a confirmed start nor a safe retry.
func launchStarted(err error) any {
	// The command may have exited successfully before its pipes drained.
	if errors.Is(err, errLaunchUnknown) || errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err == nil
}

func runLegacyLaunch(config *Config, project, kind, permission, model, effort, name, messageFile string) int {
	if project == "" {
		fmt.Fprintln(os.Stderr, "launch: supply -project HANDLE from project_checkouts")
		return 2
	}
	dir := config.ProjectCheckouts[project]
	if !checkoutDirectoryAvailable(dir) {
		fmt.Fprintf(os.Stderr, "launch: configure an available checkout at %s\n", projectCheckoutSetting(project))
		return 2
	}
	data, err := os.ReadFile(messageFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "launch: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req := launchRequest{Kind: kind, Permission: permission, Directory: dir, Model: model, Effort: effort, Name: name, Message: string(data)}
	chat, err := startWorkerChat(ctx, req)
	out, _ := json.Marshal(map[string]any{"kind": kind, "id": chat.ID, "name": name, "project": project, "model": model, "effort": effort, "started_model": chat.Model, "started_effort": chat.Effort, "started": launchStarted(err)})
	fmt.Println(string(out))
	if err != nil {
		fmt.Fprintf(os.Stderr, "launch: %v\n", err)
		return 1
	}
	return 0
}

func startWorkerChat(ctx context.Context, req launchRequest) (launchedChat, error) {
	if _, missing := (workerspawn.Request{Model: req.Model, Effort: req.Effort}).MissingSettings(); missing != "" {
		return launchedChat{}, errors.New(missing)
	}
	switch req.Kind {
	case "", "codex":
		return launchCodex(ctx, codexControlSocket(), req)
	case "claude":
		return launchClaude(ctx, req)
	default:
		return launchedChat{}, fmt.Errorf("unknown -kind %q (codex or claude)", req.Kind)
	}
}

// claudeBinary finds the claude CLI; the user service PATH may not include
// the installer's ~/.local/bin.
func claudeBinary() string {
	if path, err := exec.LookPath("claude"); err == nil {
		return path
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "bin", "claude")
}
