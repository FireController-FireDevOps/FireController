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
	Model      string             // optional; empty keeps the user's default model
	Effort     string             // optional reasoning effort; empty keeps the default
	Name       string             // chat title shown in the app
	Message    string             // first message, run at once as the chat's first turn
	Register   func(string) error // optional durable registration before first turn
}

// launchCodex creates the chat with its settings fixed at thread start, names
// it, starts its first turn with no per-turn overrides (those would stick for
// later turns) and returns the thread ID once that turn is running. The
// app-server keeps running the turn after this client disconnects.
func launchCodex(ctx context.Context, socket string, req launchRequest) (string, error) {
	if strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.Name) == "" {
		return "", errors.New("launch needs a -name and a first message")
	}
	if _, err := os.Stat(socket); err != nil {
		return "", fmt.Errorf("no shared Codex app-server at %s (codex app-server daemon)", socket)
	}
	rpc, err := dialAppServer(ctx, socket)
	if err != nil {
		return "", err
	}
	defer rpc.Close()
	return launchCodexRPC(rpc, req)
}

func launchCodexRPC(rpc *appServerRPC, req launchRequest) (string, error) {
	params := map[string]any{"cwd": req.Directory, "threadSource": "user"}
	if req.Model != "" {
		params["model"] = req.Model
	}
	if req.Effort != "" {
		params["config"] = map[string]any{"model_reasoning_effort": req.Effort}
	}
	var started struct {
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoningEffort"`
		Thread          struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	if err := rpc.call("thread/start", params, &started); err != nil {
		return "", err
	}
	thread := started.Thread.ID
	if thread == "" {
		return "", errors.New("thread/start returned no thread")
	}
	if err := rpc.call("thread/name/set", map[string]any{"threadId": thread, "name": req.Name}, nil); err != nil {
		return thread, err
	}
	if req.Register != nil {
		if started.Model != req.Model || started.ReasoningEffort != req.Effort {
			return thread, errors.New("thread/start did not confirm the requested model and effort; no wake or task sent")
		}
		if err := req.Register(thread); err != nil {
			return thread, err
		}
	}
	var turn struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	input := []map[string]any{{"type": "text", "text": req.Message}}
	if err := rpc.call("turn/start", map[string]any{"threadId": thread, "input": input}, &turn); err != nil {
		return thread, err
	}
	if !workerspawn.Token(turn.Turn.ID, 128) {
		return thread, errors.New("turn/start did not confirm an actual turn ID")
	}
	return thread, nil
}

// launchClaude starts a background Claude Code session with Remote Control on,
// so it shows in claude.ai/code and the Claude app and stays reachable for
// wakes through its messaging socket. Model, effort and permission mode are
// fixed at start; the first message runs at once.
func launchClaude(ctx context.Context, req launchRequest) (string, error) {
	if req.Register != nil {
		return "", errors.New("Claude background launch cannot register a chat before its first prompt")
	}
	if strings.TrimSpace(req.Message) == "" || strings.TrimSpace(req.Name) == "" || req.Permission == "" {
		return "", errors.New("a Claude launch needs a -name, -permission-mode and a first message")
	}
	args := []string{"--bg", "-n", req.Name, "--remote-control", "--permission-mode", req.Permission}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if req.Effort != "" {
		args = append(args, "--effort", req.Effort)
	}
	args = append(args, "--", req.Message)
	cmd := exec.CommandContext(ctx, claudeBinary(), args...)
	cmd.Dir = req.Directory
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	// "backgrounded · <id> · <name>" on success; Claude Code refuses folders
	// whose trust prompt was never accepted.
	for _, line := range strings.Split(text, "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "backgrounded · "); ok {
			id, _, _ := strings.Cut(rest, " ")
			if err == nil && id != "" {
				return id, nil
			}
		}
	}
	if err == nil {
		err = errors.New("no session id in claude output")
	}
	return "", fmt.Errorf("%w: %s", err, text)
}

func projectCheckoutSetting(project string) string {
	return fmt.Sprintf("project_checkouts[%q]", project)
}

func runLegacyLaunch(config *Config, project, kind, permission, model, effort, name, messageFile string) int {
	if project == "" {
		fmt.Fprintln(os.Stderr, "launch: supply -project HANDLE from project_checkouts")
		return 1
	}
	dir := config.ProjectCheckouts[project]
	if !checkoutDirectoryAvailable(dir) {
		fmt.Fprintf(os.Stderr, "launch: configure an available checkout at %s\n", projectCheckoutSetting(project))
		return 1
	}
	data, err := os.ReadFile(messageFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "launch: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req := launchRequest{Kind: kind, Permission: permission, Directory: dir, Model: model, Effort: effort, Name: name, Message: string(data)}
	id, err := startWorkerChat(ctx, req)
	out, _ := json.Marshal(map[string]any{"kind": kind, "id": id, "name": name, "project": project, "model": model, "effort": effort, "started": err == nil})
	fmt.Println(string(out))
	if err != nil {
		fmt.Fprintf(os.Stderr, "launch: %v\n", err)
		return 1
	}
	return 0
}

func startWorkerChat(ctx context.Context, req launchRequest) (string, error) {
	switch req.Kind {
	case "", "codex":
		return launchCodex(ctx, codexControlSocket(), req)
	case "claude":
		return launchClaude(ctx, req)
	default:
		return "", fmt.Errorf("unknown -kind %q (codex or claude)", req.Kind)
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
