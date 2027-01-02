package mcpadapter_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestFleetWakeReportSDKAndCLIReadOnlyParity(t *testing.T) {
	f := mutationFixture(t)
	grant := func(project, label string, permissions []string) string {
		t.Helper()
		syntheticToken := "synthetic-private-fleet-report-" + label
		digest := sha256.Sum256([]byte(syntheticToken))
		body, _ := json.Marshal(map[string]any{"token_sha256": hex.EncodeToString(digest[:]), "any_worker": true, "permissions": permissions})
		apiRequest(t, f.handler, "POST", "/api/v1/projects/"+project+"/credentials", f.admin, "fleet-report-grant-"+label, "", string(body), http.StatusOK)
		path := filepath.Join(t.TempDir(), label+".token")
		if err := os.WriteFile(path, []byte(syntheticToken), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	managerCredential := grant(f.project, "manager", []string{"manage"})
	readerCredential := grant(f.project, "reader", []string{"read"})
	foreignProject := apiRequest(t, f.handler, "POST", "/api/v1/projects", f.admin, "fleet-report-foreign-project", "", `{"name":"Foreign","repository":"example/foreign"}`, http.StatusOK)["id"].(string)
	foreignWorker := apiRequest(t, f.handler, "POST", "/api/v1/projects/"+foreignProject+"/workers", f.admin, "fleet-report-foreign-worker", "", `{"worker_type":"permanent","name":"Foreign worker"}`, http.StatusOK)["id"].(string)
	foreignCredential := grant(foreignProject, "foreign-manager", []string{"manage"})
	// The single retained message would also satisfy omitted selectors.
	// Inspect each actual SDK/CLI read, including deliberately omitted defaults.
	selected := url.Values{"hours": {"1"}, "limit": {"2"}, "worker_id": {f.recipient}}
	type expectedRead struct {
		project, worker string
		query           url.Values
	}
	wantReads := []expectedRead{
		{f.project, f.sender, selected}, // manager SDK
		{f.project, f.sender, selected}, // manager CLI
		{f.project, f.sender, selected}, // reader SDK
		{f.project, f.sender, selected}, // reader CLI
		{f.project, f.sender, selected}, // read/write SDK
		{f.project, f.sender, selected}, // read/write CLI
		{foreignProject, foreignWorker, nil},
		{foreignProject, foreignWorker, url.Values{"worker_id": {f.recipient}}},
		{f.project, f.sender, nil},
		{f.project, f.sender, nil},
	}
	var reportReads atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/wake/report") {
			i := reportReads.Add(1) - 1
			if i >= int64(len(wantReads)) {
				t.Error("unexpected additional wake report request")
			} else {
				want := wantReads[i]
				if r.Method != "GET" || r.Header.Get("Idempotency-Key") != "" ||
					r.Header.Get("X-FC-Worker") != want.worker ||
					r.URL.Path != "/api/v1/projects/"+want.project+"/wake/report" ||
					r.URL.RawQuery != want.query.Encode() {
					t.Errorf("wake report request %d lost bound selectors: got %s %s?%s worker=%q, want query=%q worker=%q", i+1, r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("X-FC-Worker"), want.query.Encode(), want.worker)
				}
			}
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	identity := profile.Context{Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	path := profiles(t, map[string]profile.Context{"chosen": identity}, managerCredential)
	session := connect(t, adapter(t, path, "chosen"), "2025-06-18")
	decodeResult(t, call(t, session, "inbox_send", map[string]any{"recipient_worker_id": f.recipient, "body": "PRIVATE_WAKE_REPORT_BODY", "idempotency_key": "fleet-report-message"}), &client.MessageReceipt{})
	var eventsBefore int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
	providersBefore := f.providers.Load()
	tools, err := allDiscoveredTools(t, session)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name != "fleet_wake_report" {
			continue
		}
		found = true
		if !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Fatal("incorrect read annotations", tool.Annotations)
		}
	}
	if !found {
		t.Fatal("wake report missing from discovery")
	}
	result := call(t, session, "fleet_wake_report", map[string]any{"hours": 1, "limit": 2, "worker_id": f.recipient})
	var sdk client.FleetWakeReport
	decodeResult(t, result, &sdk)
	if len(sdk.Items) != 1 || sdk.Items[0].WorkerID != f.recipient || sdk.Items[0].Cause != "message.sent" || sdk.Items[0].Count != 1 || sdk.Items[0].AttemptedCount != nil || sdk.Items[0].DeliveredCount != nil || sdk.Items[0].NextFireAt != nil {
		t.Fatal("SDK changed evidence", sdk)
	}
	var stdout, stderr bytes.Buffer
	if code := cli.RunContext(t.Context(), []string{"--profiles-file", path, "--profile", "chosen", "workers", "wake-report", "--hours", "1", "--limit", "2", "--worker", f.recipient}, nil, &stdout, &stderr); code != cli.ExitSuccess || stderr.Len() != 0 || strings.Contains(stdout.String(), "PRIVATE_WAKE_REPORT_BODY") {
		t.Fatal(code, stdout.String(), stderr.String())
	}
	var command client.FleetWakeReport
	if json.Unmarshal(stdout.Bytes(), &command) != nil || len(command.Items) != 1 || command.Items[0].Count != sdk.Items[0].Count || command.Items[0].WorkerID != sdk.Items[0].WorkerID || command.Items[0].Cause != sdk.Items[0].Cause {
		t.Fatal("CLI and MCP disagree", command, sdk)
	}
	for _, credential := range []struct{ name, path string }{{"reader", readerCredential}, {"read_writer", f.credential}} {
		t.Run(credential.name, func(t *testing.T) {
			limitedPath := profiles(t, map[string]profile.Context{"chosen": identity}, credential.path)
			limitedSession := connect(t, adapter(t, limitedPath, "chosen"), "2025-06-18")
			allowed := call(t, limitedSession, "fleet_wake_report", map[string]any{"hours": 1, "limit": 2, "worker_id": f.recipient})
			var projected client.FleetWakeReport
			decodeResult(t, allowed, &projected)
			encoded, _ := json.Marshal(allowed.StructuredContent)
			if projected.ProjectID != f.project || projected.Projection != "project_read" || len(projected.Items) != 0 || projected.EventsScanned != 0 || strings.Contains(string(encoded), "PRIVATE_WAKE_REPORT_BODY") {
				t.Fatal("project read changed or exposed report evidence", projected)
			}
			stdout.Reset()
			stderr.Reset()
			if code := cli.RunContext(t.Context(), []string{"--profiles-file", limitedPath, "--profile", "chosen", "workers", "wake-report", "--hours", "1", "--limit", "2", "--worker", f.recipient}, nil, &stdout, &stderr); code != cli.ExitSuccess || stderr.Len() != 0 || strings.Contains(stdout.String(), "PRIVATE_WAKE_REPORT_BODY") {
				t.Fatal(code, stdout.String(), stderr.String())
			}
			var command client.FleetWakeReport
			if json.Unmarshal(stdout.Bytes(), &command) != nil || command.ProjectID != f.project || command.Projection != projected.Projection || len(command.Items) != 0 || command.EventsScanned != 0 {
				t.Fatal("project reader CLI and MCP disagree", command, projected)
			}
		})
	}
	foreignIdentity := identity
	foreignIdentity.ProjectID, foreignIdentity.WorkerID = foreignProject, foreignWorker
	foreignPath := profiles(t, map[string]profile.Context{"chosen": foreignIdentity}, foreignCredential)
	foreignSession := connect(t, adapter(t, foreignPath, "chosen"), "2025-06-18")
	var ownForeign client.FleetWakeReport
	decodeResult(t, call(t, foreignSession, "fleet_wake_report", map[string]any{}), &ownForeign)
	if ownForeign.ProjectID != foreignProject || ownForeign.Projection != "" || len(ownForeign.Items) != 0 {
		t.Fatal("foreign manager escaped its project", ownForeign)
	}
	refusal := call(t, foreignSession, "fleet_wake_report", map[string]any{"worker_id": f.recipient})
	diagnosticResult(t, refusal, "not_found", false)
	encoded, _ := json.Marshal(refusal.StructuredContent)
	if strings.Contains(string(encoded), f.recipient) || strings.Contains(string(encoded), `"items"`) || strings.Contains(string(encoded), `"target"`) {
		t.Fatal("foreign manager received peer fields", string(encoded))
	}
	wrongProjectPath := profiles(t, map[string]profile.Context{"chosen": identity}, foreignCredential)
	wrongProjectSession := connect(t, adapter(t, wrongProjectPath, "chosen"), "2025-06-18")
	diagnosticResult(t, call(t, wrongProjectSession, "fleet_wake_report", map[string]any{}), "forbidden", false)
	stdout.Reset()
	stderr.Reset()
	if code := cli.RunContext(t.Context(), []string{"--profiles-file", wrongProjectPath, "--profile", "chosen", "workers", "wake-report"}, nil, &stdout, &stderr); code == cli.ExitSuccess || stdout.Len() != 0 || !strings.Contains(stderr.String(), "forbidden") {
		t.Fatal("wrong project CLI did not fail closed", code, stdout.String(), stderr.String())
	}
	var eventsAfter int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events`).Scan(&eventsAfter); err != nil || eventsAfter != eventsBefore || reportReads.Load() != int64(len(wantReads)) || f.providers.Load() != providersBefore {
		t.Fatal("report mutated, retried or accessed provider", err, eventsBefore, eventsAfter, reportReads.Load(), f.providers.Load())
	}
}
