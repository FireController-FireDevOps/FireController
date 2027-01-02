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
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

const verifiedChat = "01a1fb81-dc7a-7f33-bdee-000000000004"

type verifiedLaunchFixture struct {
	finished   workerspawn.Finish
	steps      []string
	refusal    error
	claimKey   string
	launchKind string
}

func (f *verifiedLaunchFixture) ClaimExistingWorkerLaunch(_ context.Context, id, key string, req workerspawn.ExistingLaunch) (workerspawn.Assignment, error) {
	f.steps = append(f.steps, "claim")
	f.claimKey = key
	if f.launchKind == "wrong-assignment" {
		return workerspawn.Assignment{}, nil
	}
	return req.Assignment, nil
}
func (f *verifiedLaunchFixture) RegisterWorkerLaunchWake(_ context.Context, id, key string, request workerspawn.WakeRegistration, assignment workerspawn.Assignment, kind string) (client.WakeLaunchReceipt, error) {
	f.steps = append(f.steps, "register")
	if !request.Valid() || id != "launch-5" || request.Claim != f.claimKey || request.Host != "host-2" || request.ChatID != verifiedChat || request.ExpectedJobRevision != 7 || assignment.WorkerID != "worker-1" || kind != "codex" {
		return client.WakeLaunchReceipt{}, errors.New("incorrect assignment or target")
	}
	return client.WakeLaunchReceipt{}, f.refusal
}
func (f *verifiedLaunchFixture) FinishWorkerLaunch(_ context.Context, id, key string, result workerspawn.Finish) error {
	f.steps = append(f.steps, "finish")
	f.finished = result
	if !result.Valid() || id != "launch-5" || result.Claim != f.claimKey || result.Host != "host-2" {
		return errors.New("wrong finish claim")
	}
	if f.refusal == nil && f.launchKind == "codex" {
		if result.Reason != "" || result.ChatID != verifiedChat {
			return errors.New("wrong success outcome")
		}
	} else if result.Reason != "launch_unconfirmed" {
		return errors.New("refusal reported as success")
	}
	return nil
}

func TestVerifiedLaunchOrdersRegistrationBeforeTask(t *testing.T) {
	for _, mode := range []string{"success", "refusal", "wrong-assignment"} {
		t.Run(mode, func(t *testing.T) {
			f := &verifiedLaunchFixture{launchKind: "codex"}
			if mode == "refusal" {
				f.refusal = errors.New("binding unavailable")
			}
			if mode == "wrong-assignment" {
				f.launchKind = "wrong-assignment"
			}
			_, err := launchRegisteredCodex(t.Context(), f, "project-one", "host-2", "launch-5", "/synthetic", "gpt-new-sol", "high", workerspawn.Assignment{WorkerID: "worker-1", JobID: "job-9", Revision: 7}, func(_ context.Context, req launchRequest) (launchedChat, error) {
				f.steps = append(f.steps, "create")
				for _, need := range []string{"wake target: registered", "no local profile", "project-one", "worker-1", "job-9", "gpt-new-sol", "high", "revision 7", "if that is refused, stop"} {
					if !strings.Contains(strings.ToLower(req.Message), need) {
						t.Fatalf("missing %s in startup message", need)
					}
				}
				if strings.Contains(req.Message, "worker_wake_location_claim") {
					t.Fatal("the worker was asked to claim wakes")
				}
				if err := req.Register(verifiedChat); err != nil {
					return launchedChat{ID: verifiedChat}, err
				}
				f.steps = append(f.steps, "handoff")
				return launchedChat{ID: verifiedChat}, nil
			})
			want := []string{"claim", "create", "register", "handoff", "finish"}
			if mode == "refusal" {
				want = []string{"claim", "create", "register", "finish"}
			}
			if mode == "wrong-assignment" {
				want = []string{"claim", "finish"}
			}
			if (err == nil) != (mode == "success") || !reflect.DeepEqual(f.steps, want) {
				t.Fatalf("steps=%v want %v, err=%v", f.steps, want, err)
			}
		})
	}
}

func TestLaunchModelRoleAndDeliberateOverride(t *testing.T) {
	cfg := LaunchModels{Sol: "gpt-current-sol", Astra: "gpt-current-astra"}
	if got, warn, err := cfg.resolve("sol", "", "high"); err != nil || got != cfg.Sol || warn != "" {
		t.Fatal(got, warn, err)
	}
	if got, warn, err := cfg.resolve("astra", "gpt-old-astra", "persistent"); err != nil || got != "gpt-old-astra" || !strings.Contains(warn, cfg.Astra) {
		t.Fatal(got, warn, err)
	}
	if _, _, err := cfg.resolve("sol", "", "persistent"); err == nil {
		t.Fatal("invalid effort")
	}
	if _, _, err := cfg.resolve("gpt-old-sol", "", "high"); err == nil {
		t.Fatal("version accepted as a role")
	}
}

func TestCodexLaunchRequiresAcknowledgedTurnID(t *testing.T) {
	for _, raw := range []string{"", "null", "{}", `{"turn":{"id":""}}`, `{"turn":{"id":"real-turn"}}`} {
		t.Run(raw, func(t *testing.T) {
			local, remote := net.Pipe()
			defer local.Close()
			_ = local.SetDeadline(time.Now().Add(3 * time.Second))
			registered := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				defer remote.Close()
				_ = remote.SetDeadline(time.Now().Add(3 * time.Second))
				rpc := &appServerRPC{conn: remote, reader: bufio.NewReader(remote)}
				cases := []struct{ method, result string }{{"thread/start", `{"thread":{"id":"01a1fb81-dc7a-7f33-bdee-000000000004"},"model":"gpt-current-sol","reasoningEffort":"high"}`}, {"thread/name/set", "{}"}, {"turn/start", raw}}
				for _, item := range cases {
					var req struct {
						ID     int    `json:"id"`
						Method string `json:"method"`
					}
					bytes, err := rpc.read()
					if err != nil {
						done <- err
						return
					}
					if err = json.Unmarshal(bytes, &req); err != nil || req.Method != item.method {
						done <- fmt.Errorf("unexpected RPC: %v %q", err, req.Method)
						return
					}
					if item.method == "turn/start" {
						select {
						case <-registered:
						default:
							done <- errors.New("turn preceded wake registration")
							return
						}
					}
					if item.result != "" {
						p := []byte(fmt.Sprintf(`{"id":%d,"result":%s}`, req.ID, item.result))
						if len(p) > 125 {
							done <- errors.New("fixture exceeds short WebSocket frame")
							return
						}
						if _, err = remote.Write(append([]byte{0x81, byte(len(p))}, p...)); err != nil {
							done <- err
							return
						}
					}
				}
				done <- nil
			}()
			got, err := launchCodexRPC(&appServerRPC{conn: local, reader: bufio.NewReader(local)}, launchRequest{Name: "Test launch", Message: "No real task", Model: "gpt-current-sol", Effort: "high", Register: func(chat string) error {
				if chat != verifiedChat {
					return errors.New("wrong registration target")
				}
				close(registered)
				return nil
			}})
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			if err != nil && launchStarted(err) != nil {
				t.Fatalf("unconfirmed launch reported as %v", launchStarted(err))
			}
			if got != (launchedChat{ID: verifiedChat, Model: "gpt-current-sol", Effort: "high"}) || (err == nil) != (strings.Contains(raw, "real-turn")) {
				t.Fatalf("%+v %v", got, err)
			}
		})
	}
}

func TestVerifiedCatalogRejectsStaleOrUnsupportedConfiguredModel(t *testing.T) {
	for _, c := range []struct {
		name, model, effort, upgrade string
		override, want               bool
	}{
		{"current", "gpt-current-sol", "high", "", false, true},
		{"stale", "gpt-current-sol", "high", "gpt-new-sol", false, false},
		{"override", "gpt-current-sol", "high", "gpt-new-sol", true, true},
		{"missing", "unknown-sol", "high", "", false, false},
		{"bad effort", "gpt-current-sol", "xhigh", "", false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			left, right := net.Pipe()
			defer left.Close()
			_ = left.SetDeadline(time.Now().Add(3 * time.Second))
			var done = make(chan error, 1)
			go func() {
				defer right.Close()
				_ = right.SetDeadline(time.Now().Add(3 * time.Second))
				rpc := &appServerRPC{conn: right, reader: bufio.NewReader(right)}
				data, err := rpc.read()
				if err != nil {
					done <- err
					return
				}
				var r struct {
					ID     int    `json:"id"`
					Method string `json:"method"`
				}
				if err = json.Unmarshal(data, &r); err != nil || r.Method != "model/list" {
					done <- fmt.Errorf("wrong catalog read %q: %v", r.Method, err)
					return
				}
				payload := []byte(fmt.Sprintf(`{"id":%d,"result":{"data":[{"model":"gpt-current-sol","supportedReasoningEfforts":[{"reasoningEffort":"high"}],"upgrade":%q}]}}`, r.ID, c.upgrade))
				header := []byte{0x81, 126, byte(len(payload) >> 8), byte(len(payload))}
				_, err = right.Write(append(header, payload...))
				done <- err
			}()
			err := verifyLaunchCatalog(&appServerRPC{conn: left, reader: bufio.NewReader(left)}, c.model, "sol", c.effort, c.override)
			if wireErr := <-done; wireErr != nil {
				t.Fatal(wireErr)
			}
			if (err == nil) != c.want {
				t.Fatal(err)
			}
		})
	}
}

func TestLaunchRefusesMissingSettings(t *testing.T) {
	for _, kind := range []string{"codex", "claude"} {
		req := launchRequest{Kind: kind, Permission: "plan", Directory: t.TempDir(), Name: "Worker", Message: "First message"}
		if _, err := startWorkerChat(t.Context(), req); err == nil || err.Error() != workerspawn.ModelRequired {
			t.Fatalf("%s launch without a model: %v", kind, err)
		}
		req.Model = "fixture-model"
		if _, err := startWorkerChat(t.Context(), req); err == nil || err.Error() != workerspawn.EffortRequired {
			t.Fatalf("%s launch without an effort: %v", kind, err)
		}
	}
}

// The runtime's reply decides whether the first turn is sent: a chat opened with
// other settings gets no task.
func TestCodexLaunchStopsOnOtherSettings(t *testing.T) {
	for _, tc := range []struct {
		name, effort, reply string
		sent                bool
	}{
		{"match", "low", `"model":"asked","reasoningEffort":"low"`, true},
		{"other model", "low", `"model":"host-default","reasoningEffort":"low"`, false},
		{"other effort", "low", `"model":"asked","reasoningEffort":"high"`, false},
		{"no effort levels", workerspawn.EffortNotApplicable, `"model":"asked","reasoningEffort":null`, true},
		{"unrequested effort", workerspawn.EffortNotApplicable, `"model":"asked","reasoningEffort":"high"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local, remote := net.Pipe()
			_ = local.SetDeadline(time.Now().Add(3 * time.Second))
			var params map[string]any
			sent, message := false, ""
			done := make(chan struct{})
			go func() {
				defer close(done)
				rpc := &appServerRPC{conn: remote, reader: bufio.NewReader(remote)}
				for {
					data, err := rpc.read()
					if err != nil {
						return
					}
					var req struct {
						ID     int            `json:"id"`
						Method string         `json:"method"`
						Params map[string]any `json:"params"`
					}
					if json.Unmarshal(data, &req) != nil {
						return
					}
					result := "{}"
					switch req.Method {
					case "thread/start":
						params, result = req.Params, `{"thread":{"id":"chat"},`+tc.reply+`}`
					case "turn/start":
						sent, result = true, `{"turn":{"id":"turn"}}`
						message = req.Params["input"].([]any)[0].(map[string]any)["text"].(string)
					}
					p := []byte(fmt.Sprintf(`{"id":%d,"result":%s}`, req.ID, result))
					if _, err = remote.Write(append([]byte{0x81, byte(len(p))}, p...)); err != nil {
						return
					}
				}
			}()
			chat, err := launchCodexRPC(&appServerRPC{conn: local, reader: bufio.NewReader(local)}, launchRequest{Name: "Test", Message: "Claim " + workerspawn.ChatIDPlaceholder, Model: "asked", Effort: tc.effort})
			local.Close()
			<-done
			if sent && message != "Claim chat" {
				t.Fatalf("first message kept the placeholder: %q", message)
			}
			_, configured := params["config"]
			if sent != tc.sent || tc.sent && err != nil || !tc.sent && !errors.Is(err, errLaunchSettings) || chat.ID != "chat" || params["model"] != "asked" ||
				configured != (tc.effort != workerspawn.EffortNotApplicable) {
				t.Fatalf("sent %v, chat %+v, params %v, err %v", sent, chat, params, err)
			}
		})
	}
}

func TestClaudeLaunchReportsFullSessionID(t *testing.T) {
	const full = "3eae55c0-e69f-462b-a8ee-a12d8976760c"
	listing := []byte(`[{"id":"0bec5cfa","sessionId":"0bec5cfa-fafe-4a98-9548-6ef05dca1aa8"},{"id":"3eae55c0","sessionId":"` + full + `"}]`)
	if got := matchClaudeSession(listing, "3eae55c0"); got != full {
		t.Fatal(got)
	}
	if got := matchClaudeSession([]byte("unreadable"), "3eae55c0"); got != "3eae55c0" {
		t.Fatal(got)
	}
}

func TestMissingLaunchArgumentsAndUnknownSession(t *testing.T) {
	if code := runLegacyLaunch(&Config{}, "", "", "", "", "", "", ""); code != 2 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if id := claudeSessionID(ctx, "short"); id != "" {
		t.Fatal("unconfirmed session", id)
	}
}

func TestInterruptedClaudeLaunchNeedsConfirmation(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses a local Linux shell fixture")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n: > started\nexec /bin/sleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if claudeBinary() != script {
		t.Fatal("missing local launch fixture")
	}
	req := launchRequest{Directory: dir, Name: "test", Permission: "default", Message: "test"}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := launchClaude(ctx, req); done <- err }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("fixture never started: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, errLaunchUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("lost confirmation after start: %v", err)
	}
	if _, err := launchClaude(ctx, req); !errors.Is(err, context.Canceled) || errors.Is(err, errLaunchUnknown) {
		t.Fatalf("cancelled before start: %v", err)
	}
}

func TestClaudeBackgroundConfirmationWithFailedExit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("local shell fixture")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 'backgrounded · abc123 · test'\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if claudeBinary() != script {
		t.Fatal("missing local launch fixture")
	}
	_, err := launchClaude(t.Context(), launchRequest{Directory: dir, Name: "test", Permission: "default", Message: "test"})
	if !errors.Is(err, errLaunchUnknown) || launchStarted(err) != nil {
		t.Fatalf("contradictory result: %v", err)
	}
	// The host receives a runtime request after the worker has been created.
	// It must reach the same fixture without a second worker type.
	_, err = startWorkerChat(t.Context(), launchRequest{Kind: "claude", Model: "fixture-model", Effort: "high", Directory: dir, Name: "test", Permission: "default", Message: "test"})
	if !errors.Is(err, errLaunchUnknown) || launchStarted(err) != nil {
		t.Fatalf("host did not reach the runtime: %v", err)
	}
}

func TestUnconfirmedRegistrationReportsValidFinish(t *testing.T) {
	for _, id := range []string{"chat-4", verifiedChat} {
		t.Run(id, func(t *testing.T) {
			f := &verifiedLaunchFixture{launchKind: "unconfirmed"}
			assignment := workerspawn.Assignment{WorkerID: "worker-1", JobID: "job-9", Revision: 7}
			_, err := launchRegisteredCodex(t.Context(), f, "project-one", "host-2", "launch-5", "/synthetic", "gpt-new-sol", "high", assignment, func(_ context.Context, req launchRequest) (launchedChat, error) {
				chat := launchedChat{ID: id, Model: req.Model, Effort: req.Effort}
				if err := req.Register(id); err != nil {
					if id == verifiedChat {
						t.Fatal(err)
					}
					return chat, err
				}
				if id != verifiedChat {
					t.Fatal("invalid registration succeeded")
				}
				return chat, &rpcRejection{errors.New("turn refused")}
			})
			want := ""
			if id == verifiedChat {
				want = id
			}
			if err == nil || !reflect.DeepEqual(f.steps, []string{"claim", "register", "finish"}) || !f.finished.Valid() || f.finished.ChatID != want || f.finished.Reason != "launch_unconfirmed" || f.finished.StartedModel != "gpt-new-sol" || f.finished.StartedEffort != "high" {
				t.Fatalf("steps %v, result %+v, err %v", f.steps, f.finished, err)
			}
		})
	}
}
