package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

type fakePause struct{ value client.WorkerPause }

func (f *fakePause) WorkerPause(_ context.Context, worker ...string) (client.WorkerPause, error) {
	if len(worker) != 1 || worker[0] != f.value.WorkerID {
		return client.WorkerPause{}, fmt.Errorf("asked about %v", worker)
	}
	return f.value, nil
}

func TestAskToPauseTellsAWorkingChatOnce(t *testing.T) {
	var sent []string
	working := false
	old := sendIfWorking
	t.Cleanup(func() { sendIfWorking = old })
	sendIfWorking = func(_ context.Context, _ *Config, location client.WakeLocation, text string) (bool, error) {
		if location.Target != "chat" {
			return false, errors.New("wrong chat")
		}
		if working {
			sent = append(sent, text)
		}
		return working, nil
	}
	w := &Worker{Name: "Gameplay", key: "i/p/worker_pause_once"}
	reader := &fakePause{client.WorkerPause{WorkerID: "worker_pause_once", Revision: 1, Paused: true, Reason: "Saving credits"}}
	ask := func() {
		askToPause(t.Context(), &Config{}, w, reader, func(context.Context) (client.WakeLocation, error) {
			return client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: "codex", Target: "chat"}}, nil
		})
	}
	ask()
	if len(sent) != 0 {
		t.Fatalf("a sleeping chat was told: %q", sent)
	}
	working = true
	ask()
	ask()
	if len(sent) != 1 || !strings.Contains(sent[0], "FireController is asking you to pause (worker Gameplay). Please finish up") || !strings.Contains(sent[0], "Reason: Saving credits") {
		t.Fatalf("told %q", sent)
	}
	reader.value = client.WorkerPause{WorkerID: "worker_pause_once", Revision: 2}
	ask()
	if len(sent) != 1 {
		t.Fatalf("a resumed worker was told to pause: %q", sent)
	}
	reader.value = client.WorkerPause{WorkerID: "worker_pause_once", Revision: 3, Paused: true}
	ask()
	if len(sent) != 2 || strings.Contains(sent[1], "Reason") {
		t.Fatalf("second pause: %q", sent)
	}
}

func TestDeliverIfWorkingNeverStartsAChat(t *testing.T) {
	home := shortWakeSocketTempDir(t)
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CODEX_HOME", home)
	t.Setenv("PATH", "") // queueing a Codex message or restarting a session would fail
	sessions := filepath.Join(home, "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(home, "c.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	got := make(chan string, 8)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			reader := bufio.NewReader(conn)
			_, _ = reader.ReadString('\n')
			line, _ := reader.ReadString('\n')
			got <- line
			conn.Close()
		}
	}()
	if err := os.WriteFile(filepath.Join(sessions, fmt.Sprintf("%d.x.key", os.Getpid())), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := &Config{Host: "desk", RoutineRuns: []string{"*"}}
	send := func(kind, host, status string) bool {
		t.Helper()
		data, _ := json.Marshal(claudeRegistration{PID: os.Getpid(), SessionID: "chat", MessagingSocketPath: socket, UpdatedAt: 1, Status: status})
		if err := os.WriteFile(filepath.Join(sessions, "1.json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		told, err := deliverIfWorking(t.Context(), config, client.WakeLocation{WakeLocationClaim: client.WakeLocationClaim{Kind: kind, Host: host, Target: "chat"}}, "please pause "+kind+" "+host+" "+status)
		if err != nil {
			t.Fatal(err)
		}
		return told
	}
	for _, tc := range [][3]string{{"claude", "desk", "idle"}, {"claude", "desk", ""}, {"claude", "elsewhere", "busy"}, {"codex", "desk", "busy"}, {"routine", "", "busy"}, {"", "", "busy"}} {
		if send(tc[0], tc[1], tc[2]) {
			t.Fatalf("told %v", tc)
		}
	}
	if !send("claude", "DESK", "busy") {
		t.Fatal("a working session was not told")
	}
	select {
	case line := <-got:
		if !strings.Contains(line, "please pause claude DESK busy") {
			t.Fatalf("sent %q", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing sent")
	}
	listener.Close()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not stop")
	}
	if len(got) != 0 {
		t.Fatal("a sleeping session was sent something")
	}

	// An unreadable key means nothing was sent, so a computer's ask stays pending.
	key := filepath.Join(sessions, fmt.Sprintf("%d.x.key", os.Getpid()))
	if err := errors.Join(os.Remove(key), os.Mkdir(key, 0o700)); err != nil {
		t.Fatal(err)
	}
	ask := []computers.Ask{{ID: "ask", ChatKind: "claude", ChatID: "chat", Text: "hello"}}
	if answers := passOnAsks(t.Context(), config, ask); len(answers) != 0 {
		t.Fatalf("answered an ask nobody could have been told: %+v", answers)
	}
}

func TestResumeCountsAsWaitingMessages(t *testing.T) {
	ledger, err := openHostWakeLedger(openCursorStore(filepath.Join(t.TempDir(), "cursors.json")), "host")
	if err != nil {
		t.Fatal(err)
	}
	item := client.HostWakeAttentionItem{WorkerID: "one", Kind: "codex", Target: "chat", ClaimGeneration: 1, Sequence: 2, EventType: "worker.pause_requested"}
	delta, err := ledger.accept("c1", []client.HostWakeAttentionItem{item}, nil, "")
	if err != nil || len(delta) != 0 {
		t.Fatalf("a pause became a wake: %v %v", delta, err)
	}
	item.Sequence, item.EventType = 3, "worker.resumed"
	delta, err = ledger.accept("c2", []client.HostWakeAttentionItem{item}, nil, "")
	if err != nil || delta["one"].Messages != 1 {
		t.Fatalf("a resume did not look for messages: %v %v", delta, err)
	}
}

func TestPauseRetriesOnlyConfirmedWorkingLookupFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failure := errors.New("unavailable")
		for _, status := range []string{"", "idle"} {
			if ok, err := workingClaudeStatus(status, failure); ok || err != nil {
				t.Fatalf("%q should be skipped, got %v, %v", status, ok, err)
			}
		}
		old := sendIfWorking
		defer func() { sendIfWorking = old }()
		w := &Worker{key: "i/p/worker_busy"}
		defer pausesTold.Delete(w.key)
		reader := &fakePause{client.WorkerPause{WorkerID: "worker_busy", Paused: true, Revision: 1}}
		calls := 0
		sendIfWorking = func(context.Context, *Config, client.WakeLocation, string) (bool, error) {
			calls++
			if calls == 1 {
				return workingClaudeStatus("busy", failure)
			}
			return workingClaudeStatus("busy", nil)
		}
		locate := func(context.Context) (client.WakeLocation, error) { return client.WakeLocation{}, nil }
		askToPause(t.Context(), &Config{}, w, reader, locate)
		if calls != 2 {
			t.Fatalf("got %d attempts before replay, want one retry", calls)
		}
		askToPause(t.Context(), &Config{}, w, reader, locate)
		if calls != 2 {
			t.Fatal("replayed a confirmed pause notice")
		}
		for _, uncertain := range []error{errClaudeReplyUnknown, fmt.Errorf("%w: connection closed", errSteerUnknown)} {
			reader.value.Revision++
			calls = 0
			sendIfWorking = func(context.Context, *Config, client.WakeLocation, string) (bool, error) {
				calls++
				return false, uncertain
			}
			askToPause(t.Context(), &Config{}, w, reader, locate)
			if calls != 1 {
				t.Fatalf("immediately repeated a pause notice after %v", uncertain)
			}
		}
		reader.value.Revision++
		calls = 0
		sendIfWorking = func(context.Context, *Config, client.WakeLocation, string) (bool, error) {
			calls++
			return workingClaudeStatus("busy", failure)
		}
		askToPause(t.Context(), &Config{}, w, reader, locate)
		if calls != 3 {
			t.Fatalf("persistent pre-send failure got %d attempts, want three", calls)
		}
	})
}
