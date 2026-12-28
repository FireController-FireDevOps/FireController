package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestClientsUpdateFailureReportsSelection(t *testing.T) {
	revision := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name            string
		result          clientupdate.Result
		message, action string
	}{
		{"before selection", clientupdate.Result{}, "The clients were not updated: fixture failure.", "The clients selected before are still in place unless the message says otherwise."},
		{"after selection", clientupdate.Result{State: "updated", SourceRevision: revision, PreviousRevision: strings.Repeat("a", 40)}, "Client revision " + revision + " was selected, but the update did not finish: fixture failure.", "Run clients status to inspect the selected release and wake helper before retrying."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := reportClientsUpdate(context.Background(), &stderr, tc.result, errors.New("fixture failure")); code != ExitConfig {
				t.Fatal(code)
			}
			var got struct {
				Error diagnostic `json:"error"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Error.Code != "client_update_failed" || got.Error.Message != tc.message || got.Error.Action != tc.action {
				t.Fatalf("unexpected report: %+v", got.Error)
			}
		})
	}
}

func TestClientsInvalidBundleCancellationIsNotServiceUnavailable(t *testing.T) {
	args := []string{"clients", "update", "--root", filepath.Join(t.TempDir(), "clients"), "--bundle", "not-opened.tar.gz", "--sha256", "bad", "--source", "bad"}
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		if cancelled {
			cancel()
		}
		var stdout, stderr bytes.Buffer
		code := RunContext(ctx, args, nil, &stdout, &stderr)
		cancel()
		want, diagnosticCode := ExitConfig, "client_update_failed"
		if cancelled {
			want, diagnosticCode = ExitCancelled, "cancelled"
		}
		var got struct {
			Error diagnostic `json:"error"`
		}
		if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || code != want || got.Error.Code != diagnosticCode || stdout.Len() != 0 {
			t.Fatalf("cancelled=%t code=%d stdout=%s stderr=%s decode=%v", cancelled, code, &stdout, &stderr, err)
		}
	}
	// An actual service response may carry an uncertain mutation outcome.
	// Cancellation cannot erase that already-observed diagnostic.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stderr bytes.Buffer
	code := reportClients(ctx, &stderr, &client.Error{Code: "service_unavailable", Message: "fixture", Action: "retain key", OutcomeUnknown: true})
	var got struct {
		Error diagnostic `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || code != ExitCancelled || got.Error.Code != "service_unavailable" || !got.Error.OutcomeUnknown {
		t.Fatalf("lost service evidence: code=%d stderr=%s err=%v", code, &stderr, err)
	}
}

func TestClientsRejectsRelativeDefaultButPinsExplicitProfilesFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	env := map[string]string{"HOME": "relative-home", "APPDATA": "relative-appdata", "home": "relative-plan9", "FC_PROFILE": "fixture"}
	directory := profile.ConfigDirectory(env)
	if directory == "" || filepath.IsAbs(directory) {
		t.Skip("platform does not provide a relative fallback")
	}
	file := filepath.Join(directory, "firecontroller", "profiles.json")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`{"version":1,"profiles":{"fixture":{"server_url":"https://example.invalid","instance_id":"instance","project_id":"project","worker_id":"worker","credential_file":"token"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, code := selectedClientsBinding(invocation{}, env, &stderr)
	var report struct {
		Error diagnostic `json:"error"`
	}
	if err := json.Unmarshal(stderr.Bytes(), &report); err != nil || got != nil || code != ExitConfig || report.Error.Code != "config_directory_unavailable" {
		t.Fatalf("relative default accepted: binding=%+v code=%d stderr=%s err=%v", got, code, &stderr, err)
	}
	stderr.Reset()
	got, code = selectedClientsBinding(invocation{hasProfilesFile: true, profilesFile: file}, env, &stderr)
	absolute, err := filepath.Abs(file)
	if err != nil || code != ExitSuccess || got == nil || got.ProfilesFile != absolute || got.Profile != "fixture" || stderr.Len() != 0 {
		t.Fatalf("explicit relative path not pinned: binding=%+v code=%d stderr=%s err=%v", got, code, &stderr, err)
	}
}

func TestClientsUpdateCancellationReportsSelection(t *testing.T) {
	revision := strings.Repeat("b", 40)
	for _, result := range []clientupdate.Result{{}, {State: "updated", SourceRevision: revision}} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var stderr bytes.Buffer
		code := reportClientsUpdate(ctx, &stderr, result, fmt.Errorf("helper transition: %w", ctx.Err()))
		var got struct {
			Error diagnostic `json:"error"`
		}
		if err := json.Unmarshal(stderr.Bytes(), &got); err != nil || code != ExitCancelled || got.Error.Code != "cancelled" {
			t.Fatalf("result=%+v code=%d stderr=%s decode=%v", result, code, &stderr, err)
		}
		if result.State == "updated" && (!strings.Contains(got.Error.Message, revision+" was selected") || !strings.Contains(got.Error.Message, "helper transition") || !strings.Contains(got.Error.Action, "clients status")) {
			t.Fatalf("lost selected release evidence: %+v", got.Error)
		}
		if result.State == "" && strings.Contains(got.Error.Message, "was selected") {
			t.Fatalf("asserted selection before it happened: %+v", got.Error)
		}
	}
}

func TestClientsStatusPreCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var stdout, stderr bytes.Buffer
	code := RunContext(ctx, []string{"clients", "status", "--root", filepath.Join(t.TempDir(), "absent")}, nil, &stdout, &stderr)
	if code != ExitCancelled || stdout.Len() != 0 || !strings.Contains(stderr.String(), "cancelled") {
		t.Fatalf("code=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}
