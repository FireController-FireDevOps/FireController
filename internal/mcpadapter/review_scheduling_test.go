package mcpadapter_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestSchedulingSDKBoundControlsAndDiscovery(t *testing.T) {
	f := mutationFixture(t)
	if err := reviewexec.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	engine, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "scheduling-fixture", Provider: "synthetic", Account: "fixture", Channels: []string{"cli", "hosted"}}})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	engine.Register(mux)
	opvars.Register(mux, f.store, engine.SettingStores()...)
	server := httptest.NewServer(mux)
	defer server.Close()
	writerProfile := profiles(t, map[string]profile.Context{"chosen": {Profile: "chosen", ServerURL: server.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}}, f.credential)
	stdioWriter := reviewControlsStdio(t, writerProfile, "chosen")
	writer := connect(t, f.adapter(t, server.URL, f.sender), "")
	beforeProviders := f.providers.Load()
	var initial client.ReviewScheduling
	decodeResult(t, call(t, writer, "review_scheduling_read", nil), &initial)
	if initial.Revision != 0 || initial.AutomaticHosted || initial.PausedPulls == nil {
		t.Fatal(initial)
	}
	type receipt struct {
		Key      string `json:"key"`
		Revision int64  `json:"revision"`
		Outcome  string `json:"outcome"`
	}
	set := func(key, value string, revision int64, idempotency string) receipt {
		t.Helper()
		var out receipt
		decodeResult(t, call(t, stdioWriter, "setting_set", map[string]any{"key": key, "scope": "project", "value": value, "expected_revision": revision, "idempotency_key": idempotency}), &out)
		return out
	}
	first := set(settingsmodel.AutomaticHosted, "on", 0, "writer-enable")
	replay := set(settingsmodel.AutomaticHosted, "on", 0, "writer-enable")
	if first != replay || first.Revision != 1 || first.Outcome != "updated" {
		t.Fatal(first, replay)
	}
	// CLI opt-in is independent of Hosted, and both share one authorizer.
	set(settingsmodel.AutomaticHosted, "off", 1, "writer-hosted-off")
	set(settingsmodel.AutomaticCLI, "on", 2, "writer-cli-enable")
	var automatic client.ReviewScheduling
	decodeResult(t, call(t, writer, "review_scheduling_read", nil), &automatic)
	if automatic.AutomaticHosted || !automatic.AutomaticCLI || automatic.AuthorizingWorkerID != f.sender {
		t.Fatal("CLI opt-in lost shared authorization", automatic)
	}
	set(settingsmodel.AutomaticHosted, "on", 3, "writer-hosted-on")
	decodeResult(t, call(t, writer, "review_scheduling_read", nil), &automatic)
	if !automatic.AutomaticHosted || !automatic.AutomaticCLI {
		t.Fatal("Hosted change altered CLI opt-in", automatic)
	}
	// Setting a channel on again rearms it as a new revision.
	if again := set(settingsmodel.AutomaticHosted, "on", 4, "writer-hosted-rearm"); again.Revision != 5 || again.Outcome != "updated" {
		t.Fatal("reasserting automatic Hosted did not rearm it", again)
	}
	set(settingsmodel.AutomaticCLI, "off", 5, "writer-cli-disable")
	decodeResult(t, call(t, writer, "review_scheduling_read", nil), &automatic)
	if !automatic.AutomaticHosted || automatic.AutomaticCLI {
		t.Fatal("explicit CLI disable was lost", automatic)
	}
	var paused client.ReviewRequestReceipt
	decodeResult(t, call(t, writer, "review_pull_scheduling_update", map[string]any{"pull_number": 7, "expected_revision": 0, "paused": true, "reason": "Preparing changes", "idempotency_key": "pause-before-intent"}), &paused)
	if paused.ID != strconv.Itoa(7) || paused.Revision != 1 {
		t.Fatal(paused)
	}
	var state client.ReviewPullScheduling
	decodeResult(t, call(t, writer, "review_pull_scheduling_read", map[string]any{"pull_number": 7}), &state)
	if !state.Paused || state.Reason != "Preparing changes" || state.ProjectID != f.project {
		t.Fatal(state)
	}
	decodeResult(t, call(t, writer, "review_pull_scheduling_update", map[string]any{"pull_number": 7, "expected_revision": 1, "paused": false, "idempotency_key": "resume-before-intent"}), &paused)
	decodeResult(t, call(t, writer, "review_pull_scheduling_read", map[string]any{"pull_number": 7}), &state)
	if state.Paused || state.Reason != "" || state.Revision != 2 {
		t.Fatal(state)
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"review_scheduling_read", map[string]any{"project_id": "foreign"}},
		{"review_pull_scheduling_read", map[string]any{"pull_number": 0}},
		{"review_pull_scheduling_update", map[string]any{"pull_number": 7, "expected_revision": 2, "paused": nil, "idempotency_key": "null-pause"}},
		{"review_pull_scheduling_update", map[string]any{"pull_number": 7, "expected_revision": 2, "paused": true, "reason": nil, "idempotency_key": "null-reason"}},
	} {
		diagnosticResult(t, call(t, stdioWriter, tc.name, tc.args), "invalid_arguments", false)
	}
	listed, err := allDiscoveredTools(t, stdioWriter)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range listed.Tools {
		if tool.Name != "review_scheduling_read" && tool.Name != "review_pull_scheduling_read" && tool.Name != "review_pull_scheduling_update" {
			continue
		}
		seen++
		write := tool.Name == "review_pull_scheduling_update"
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint == write || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint != write {
			t.Fatal("unsafe annotations", tool.Name)
		}
	}
	if seen != 3 || f.providers.Load() != beforeProviders {
		t.Fatal("missing tools or provider work", seen, f.providers.Load(), beforeProviders)
	}
	for _, table := range []string{"review_selections", "review_operations", "review_execution_attempts"} {
		var n int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal("handler started review work", table, n, err)
		}
	}
}
