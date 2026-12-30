package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

type workerLaunchFixture struct {
	launch   workerspawn.Launch
	claims   []string
	finishes []string
	result   workerspawn.Finish
}

func (*workerLaunchFixture) NextWorkerLaunch(context.Context, string) (string, error) {
	panic("unexpected read")
}

func (f *workerLaunchFixture) ClaimWorkerLaunch(_ context.Context, _, _, key string) (workerspawn.Claim, error) {
	f.claims = append(f.claims, key)
	if len(f.claims) == 1 {
		return workerspawn.Claim{}, &client.Error{Code: "connection_failed", OutcomeUnknown: true}
	}
	return workerspawn.Claim{Launch: &f.launch}, nil
}

func (f *workerLaunchFixture) FinishWorkerLaunch(_ context.Context, _, key string, result workerspawn.Finish) error {
	f.finishes = append(f.finishes, key)
	f.result = result
	if len(f.finishes) == 1 {
		return &client.Error{Code: "connection_failed", OutcomeUnknown: true}
	}
	return nil
}

func TestWorkerLaunchHostDelivery(t *testing.T) {
	checkout := func() string {
		t.Helper()
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	root := checkout()
	otherCheckout := checkout()
	replacedCheckout := filepath.Join(root, "replaced")
	if err := os.Symlink(otherCheckout, replacedCheckout); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, mode, checkout, id, reason string
		err                                    error
	}{
		{name: "codex", kind: "codex", checkout: root, id: "01a1fb81-dc7a-7f33-bdee-000000000001"},
		{name: "claude", kind: "claude", mode: "acceptEdits", checkout: otherCheckout, id: "01a1fb81-dc7a-7f33-bdee-000000000002"},
		{name: "uncertain", kind: "codex", checkout: root, id: "01a1fb81-dc7a-7f33-bdee-000000000003", reason: "launch_unconfirmed", err: errors.New("turn response lost")},
		{name: "other settings", kind: "codex", checkout: root, id: "01a1fb81-dc7a-7f33-bdee-000000000004", reason: workerspawn.SettingsMismatch, err: errLaunchSettings},
		{name: "checkout replaced by a symlink", kind: "claude", mode: "plan", checkout: replacedCheckout, reason: "directory_unavailable"},
		{name: "missing checkout", kind: "codex", reason: workerspawn.ProjectCheckoutMissing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &workerLaunchFixture{launch: workerspawn.Launch{
				Host: "workstation", Kind: tc.kind, PermissionMode: tc.mode, Model: "fixture-model",
				Effort: "high", Name: "Worker", Message: "First message",
			}}
			starts := 0
			err := deliverWorkerLaunch(t.Context(), f, "workstation", "launch", "project-a", tc.checkout, func(_ context.Context, req launchRequest) (launchedChat, error) {
				starts++
				if req.Kind != tc.kind || req.Permission != tc.mode || req.Directory != tc.checkout || req.Model != f.launch.Model ||
					req.Effort != f.launch.Effort || req.Name != f.launch.Name || req.Message != f.launch.Message {
					t.Fatal(req)
				}
				return launchedChat{ID: tc.id, Model: "reported-model", Effort: "low"}, tc.err
			})
			if err != nil || len(f.claims) != 2 || f.claims[0] != f.claims[1] || len(f.finishes) != 2 || f.finishes[0] != f.finishes[1] ||
				f.result.Claim != f.claims[0] || f.result.ChatID != tc.id || f.result.Reason != tc.reason || !f.result.Valid() {
				t.Fatalf("result %+v, err %v", f.result, err)
			}
			wantStarts := 0
			if tc.id != "" {
				wantStarts = 1
			}
			if (f.result.StartedModel == "reported-model" && f.result.StartedEffort == "low") != (wantStarts == 1) {
				t.Fatalf("started settings not recorded: %+v", f.result)
			}
			if starts != wantStarts {
				t.Fatalf("unexpected number of launcher calls: %d", starts)
			}
		})
	}
}

type workerLaunchQueueFixture struct {
	workerLaunchFixture
	next func() (string, error)
}

func (f *workerLaunchQueueFixture) NextWorkerLaunch(context.Context, string) (string, error) {
	return f.next()
}

func TestWorkerLaunchUnavailableRouteBackoffAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		missing := &client.Error{Status: http.StatusNotFound, Code: "unsupported_operation"}
		projectMissing := &client.Error{Status: http.StatusNotFound, Code: "not_found"}
		responses := []error{missing, missing, projectMissing, missing, nil, missing}
		want := []time.Duration{0, 5 * time.Minute, 10 * time.Minute, 10*time.Minute + 5*time.Second, 15*time.Minute + 5*time.Second, 15*time.Minute + 5*time.Second}
		var logOutput bytes.Buffer
		previous := log.Writer()
		log.SetOutput(&logOutput)
		defer log.SetOutput(previous)

		start := time.Now()
		var times []time.Duration
		f := &workerLaunchQueueFixture{
			next: func() (string, error) {
				i := len(times)
				if i == len(responses) {
					cancel()
					return "", nil
				}
				times = append(times, time.Since(start))
				return "", responses[i]
			},
		}
		followWorkerLaunches(ctx, "workstation", "project-a", "", f)
		if !slices.Equal(times, want) {
			t.Fatalf("polls at %v, want %v", times, want)
		}
		if got := strings.Count(logOutput.String(), "worker launch route unavailable"); got != 2 {
			t.Fatalf("expected one warning per unsupported interval, got %d: %s", got, logOutput.String())
		}
	})
}
