package mcpadapter_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestFleetWakeReportSDKAndCLIReadOnlyParity(t *testing.T) {
	f := mutationFixture(t)
	var reportReads atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/wake/report") {
			reportReads.Add(1)
			if r.Method != "GET" || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-FC-Worker") != f.sender {
				t.Error("wake report lost bound read-only request")
			}
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	identity := profile.Context{Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	path := profiles(t, map[string]profile.Context{"chosen": identity}, f.credential)
	session := connect(t, adapter(t, path, "chosen"), "2025-06-18")
	decodeResult(t, call(t, session, "inbox_send", map[string]any{"recipient_worker_id": f.recipient, "body": "PRIVATE_WAKE_REPORT_BODY", "idempotency_key": "fleet-report-message"}), &client.MessageReceipt{})
	var eventsBefore int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events`).Scan(&eventsBefore); err != nil {
		t.Fatal(err)
	}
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
	var eventsAfter int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM events`).Scan(&eventsAfter); err != nil || eventsAfter != eventsBefore || reportReads.Load() != 2 || f.providers.Load() != 1 {
		t.Fatal("report mutated, retried or accessed provider", err, eventsBefore, eventsAfter, reportReads.Load(), f.providers.Load())
	}
}
