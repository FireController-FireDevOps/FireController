package mcpadapter_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestProjectOwnerSDKManagementAndSelectedWorker(t *testing.T) {
	f := mutationFixture(t)
	if err := reviewexec.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	engine, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "sdk-capability", Provider: "synthetic", Account: "fixture", Channels: []string{"cli", "hosted"}}}, reviewexec.WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	engine.Register(mux)
	opvars.Register(mux, f.store, engine.SettingStores()...)
	f.handler = mux
	setup := func(method, path string, body any, selected ...string) map[string]any {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+f.admin)
		r.Header.Set("Idempotency-Key", core.NewID("setup"))
		actor := f.sender
		if len(selected) > 0 {
			actor = selected[0]
		}
		r.Header.Set("X-FC-Worker", actor)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code < 200 || w.Code > 299 {
			t.Fatal(w.Code, w.Body.String())
		}
		var v map[string]any
		if json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatal("setup response")
		}
		return v
	}
	const managerToken = "synthetic-private-sdk-manager"
	digest := sha256.Sum256([]byte(managerToken))
	setup("POST", "/api/v1/projects/"+f.project+"/credentials", map[string]any{"token_sha256": hex.EncodeToString(digest[:]), "permissions": []string{"manage"}})
	setup("POST", "/api/v1/projects/"+f.project+"/reviews/execution/configuration", map[string]any{"expected_revision": 0, "capability_id": "sdk-capability", "mode": "independent", "queue": []int{2}, "channels": []string{"cli", "hosted"}, "paused": false})
	tokenFile := filepath.Join(t.TempDir(), "owner.token")
	if os.WriteFile(tokenFile, []byte(managerToken), 0600) != nil {
		t.Fatal("private token fixture")
	}
	var lose atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/workers") && lose.Swap(false) {
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, r)
			if rec.Code != 200 {
				t.Error(rec.Code, rec.Body.String())
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rec.Code)
			w.Write([]byte("{"))
			return
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	identity := profile.Context{Profile: "owner", ServerURL: server.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	session := reviewControlsStdio(t, profiles(t, map[string]profile.Context{"owner": identity}, tokenFile), "owner")
	discovered, err := allDiscoveredTools(t, session)
	if err != nil {
		t.Fatal(err)
	}
	var pointer, target bool
	for _, tool := range discovered.Tools {
		if tool.Name == "setting_list" {
			pointer = strings.Contains(tool.Description, "review_policy_read") && strings.Contains(tool.Description, "include_effective_round_defaults=true")
		}
		if tool.Name == "review_policy_read" {
			schema, err := json.Marshal(tool.InputSchema)
			target = err == nil && strings.Contains(string(schema), `"include_effective_round_defaults"`)
		}
	}
	if !pointer || !target {
		t.Fatal("cold discovery did not advertise readable effective policy", pointer, target)
	}
	for i, set := range [][2]string{
		{settingsmodel.RequiredChannels, "cli,hosted"},
		{settingsmodel.MaxReviewFiles, "100"},
		{settingsmodel.BlockOnIncoming, "on"},
		{settingsmodel.RoundDefaults, `{"hosted":{"minimum":2,"maximum":5},"cli":{"minimum":0,"maximum":8}}`},
	} {
		var receipt map[string]any
		decodeResult(t, call(t, session, "setting_set", map[string]any{"key": set[0], "scope": "project", "value": set[1], "expected_revision": i, "idempotency_key": "policy-" + strconv.Itoa(i)}), &receipt)
	}
	var current client.ReviewPolicyRecord
	decodeResult(t, call(t, session, "review_policy_read", nil), &current)
	if current.Revision != 4 || current.Policy.MaxReviewFiles != 100 || !current.Policy.BlockReviewsOnIncomingFindings || current.Policy.RoundDefaults == nil || current.Policy.RoundDefaults.Hosted.Maximum != 5 || current.Policy.RoundDefaults.CLI.Maximum != 8 {
		t.Fatal(current)
	}
	var effective client.EffectiveReviewPolicyRecord
	decodeResult(t, call(t, session, "review_policy_read", map[string]any{"include_effective_round_defaults": true}), &effective)
	if effective.Revision != current.Revision || effective.EffectiveRoundDefaults.Mode != "fixed" || effective.EffectiveRoundDefaults.Tiers != nil || effective.EffectiveRoundDefaults.Fallback.CLI.Maximum != 8 {
		t.Fatal(effective)
	}
	var configured client.ReviewRequestReceipt
	decodeResult(t, call(t, session, "review_execution_configure", map[string]any{"expected_revision": 1, "capability_id": "sdk-capability", "mode": "independent", "queue": []int{2, 4}, "channels": []string{"cli", "hosted"}, "paused": false, "idempotency_key": "execution"}), &configured)
	if configured.Revision != 2 {
		t.Fatal(configured)
	}
	for _, pair := range []struct {
		pull             int64
		channel          string
		maximum, minimum int64
	}{{2, "hosted", 3, 2}, {2, "cli", 6, 2}, {4, "hosted", 5, 2}, {4, "cli", 8, 0}} {
		var control client.ReviewRoundControl
		decodeResult(t, call(t, session, "review_rounds_read", map[string]any{"pull_number": pair.pull, "channel": pair.channel}), &control)
		if !control.Configured || control.Minimum != pair.minimum || control.Maximum != pair.maximum || control.Used != 0 || control.Closed {
			t.Fatal("SDK enrollment changed existing controls or missed defaults", control)
		}
	}
	create := map[string]any{"worker_type": "permanent", "name": "SDK Inspector", "idempotency_key": "create-worker"}
	lose.Store(true)
	diagnosticResult(t, call(t, session, "worker_create", create), "invalid_response", true)
	var worker client.WorkerCreateReceipt
	decodeResult(t, call(t, session, "worker_create", create), &worker)
	if worker.Outcome != "created" {
		t.Fatal(worker)
	}
	var pause client.WorkerPauseReceipt
	decodeResult(t, call(t, session, "worker_pause_replace", map[string]any{"worker_id": f.recipient, "expected_revision": 0, "paused": true, "reason": "Human pause", "idempotency_key": "pause-selected"}), &pause)
	var selected client.WorkerPause
	decodeResult(t, call(t, session, "worker_pause_read", map[string]any{"worker_id": f.recipient}), &selected)
	if !selected.Paused || selected.WorkerID != f.recipient {
		t.Fatal(selected)
	}
	var own client.WorkerPause
	decodeResult(t, call(t, session, "worker_pause_read", nil), &own)
	if own.WorkerID != f.sender || own.Paused {
		t.Fatal(own)
	}
	var history client.Page[client.WorkerPauseHistoryEntry]
	decodeResult(t, call(t, session, "worker_pause_history", map[string]any{"worker_id": f.recipient}), &history)
	if len(history.Items) != 1 || history.Items[0].ActorWorkerID != f.sender {
		t.Fatal(history)
	}
	job := setup("POST", "/api/v1/projects/"+f.project+"/jobs", map[string]any{"title": "Selected job", "brief": "Bound target", "worker_id": f.recipient})["id"].(string)
	var focus client.PrimaryJobReceipt
	decodeResult(t, call(t, session, "job_primary_replace", map[string]any{"worker_id": f.recipient, "expected_revision": 0, "job_id": job, "idempotency_key": "focus-selected"}), &focus)
	var selectedFocus client.PrimaryJob
	decodeResult(t, call(t, session, "job_primary_read", map[string]any{"worker_id": f.recipient}), &selectedFocus)
	if selectedFocus.JobID != job {
		t.Fatal(selectedFocus)
	}
	message := setup("POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.recipient, "body": "Selected inbox first"})["id"].(string)
	setup("POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.recipient, "body": "Selected inbox second"})
	setup("POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.sender, "body": "Selected outbox"}, f.recipient)
	var inbox client.InboxListPage
	decodeResult(t, call(t, session, "inbox_list", map[string]any{"worker_id": f.recipient, "limit": 1}), &inbox)
	if inbox.Summary != "" || len(inbox.Items) != 1 || !inbox.HasMore || inbox.Items[0].RecipientWorkerID != f.recipient {
		t.Fatal(inbox)
	}
	diagnosticResult(t, call(t, session, "inbox_list", map[string]any{"worker_id": f.sender, "limit": 1, "cursor": inbox.Cursor}), "validation_failed", false)
	var outbox client.Page[client.InboxItem]
	decodeResult(t, call(t, session, "outbox_list", map[string]any{"worker_id": f.recipient}), &outbox)
	if len(outbox.Items) != 1 || outbox.Items[0].SenderWorkerID != f.recipient {
		t.Fatal(outbox)
	}
	diagnosticResult(t, call(t, session, "inbox_ack", map[string]any{"message_id": message, "idempotency_key": "no-impersonation"}), "forbidden", false)
	newDigest := sha256.Sum256([]byte("new-private-sdk-credential"))
	var grant client.ProjectCredentialReceipt
	decodeResult(t, call(t, session, "project_credential_grant", map[string]any{"token_sha256": hex.EncodeToString(newDigest[:]), "permissions": []string{"read"}, "idempotency_key": "grant"}), &grant)
	var update client.ProjectCredentialUpdateReceipt
	decodeResult(t, call(t, session, "project_credential_update", map[string]any{"credential_id": grant.ID, "expected_permissions": []string{"read"}, "permissions": []string{"manage"}, "idempotency_key": "update"}), &update)
	if len(update.Permissions) != 3 {
		t.Fatal(update)
	}
	stale := diagnosticResult(t, call(t, session, "project_credential_update", map[string]any{"credential_id": grant.ID, "expected_permissions": []string{"read"}, "permissions": []string{"manage"}, "idempotency_key": "stale-update"}), "credential_permissions_changed", false)
	if !strings.Contains(stale.Action, "returned current_permissions") {
		t.Fatal(stale)
	}
	var revoke client.ProjectCredentialReceipt
	decodeResult(t, call(t, session, "project_credential_revoke", map[string]any{"credential_id": grant.ID, "idempotency_key": "revoke"}), &revoke)
	if revoke.Outcome != "revoked" {
		t.Fatal(revoke)
	}
	tier := func(cap, cli, hosted int) map[string]int {
		return map[string]int{"max_files": cap, "cli_minimum": 0, "cli_maximum": cli, "hosted_minimum": 0, "hosted_maximum": hosted}
	}
	tiers, _ := json.Marshal([]map[string]int{tier(9, 1, 1), tier(35, 2, 2), tier(70, 5, 4)})
	var tierReceipt map[string]any
	decodeResult(t, call(t, session, "setting_set", map[string]any{"key": settingsmodel.RoundSizeTiers, "scope": "project", "value": string(tiers), "expected_revision": current.Revision, "idempotency_key": "custom-tier-policy"}), &tierReceipt)
	var gotCustom client.EffectiveReviewPolicyRecord
	decodeResult(t, call(t, session, "review_policy_read", map[string]any{"include_effective_round_defaults": true}), &gotCustom)
	if gotCustom.Revision != current.Revision+1 || gotCustom.EffectiveRoundDefaults.Mode != "project_tiers" || gotCustom.RoundSizeTiers == nil || gotCustom.RoundSizeTiers[2].MaxFiles != 70 || gotCustom.RoundSizeTiers[2].CLIMax != 5 || gotCustom.EffectiveRoundDefaults.Fallback.CLI.Maximum != 6 {
		t.Fatal(gotCustom)
	}
	var oldRead client.ReviewPolicyRecord
	decodeResult(t, call(t, session, "review_policy_read", nil), &oldRead)
	if oldRead.Revision != current.Revision+1 || oldRead.Policy.RoundDefaults != nil {
		t.Fatal(oldRead)
	}
}

func TestProjectOwnerSDKInvalidBeforeCredentials(t *testing.T) {
	identity := localContext()
	session := reviewControlsStdio(t, profiles(t, map[string]profile.Context{"chosen": identity}, "missing-owner-token"), "chosen")
	for _, v := range []struct{ name, raw string }{
		{"inbox_snapshot", `{"worker_id":"other"}`},
		{"inbox_ack", `{"message_id":"msg-one","worker_id":"","idempotency_key":"x"}`},
		{"review_execution_configure", `{"expected_revision":0,"capability_id":"x","mode":"independent","queue":[],"channels":["cli"],"idempotency_key":"x"}`},
		{"review_attempt_settle", `{"attempt_id":"review_attempt_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","expected_revision":1,"expected_repository_id":1,"expected_head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","expected_external_id":"","external_action_stopped":null,"reason":"Stopped","evidence_reference":"proof","idempotency_key":"x"}`},
		{"worker_create", `{"worker_type":"permanent","name":" padded ","idempotency_key":"x"}`},
		{"project_credential_grant", `{"token":"raw secret","permissions":["manage"],"idempotency_key":"x"}`},
		{"project_credential_update", `{"credential_id":"credential-one","expected_permissions":["read"],"permissions":null,"idempotency_key":"x"}`},
		{"project_credential_revoke", `{"credential_id":"bad/id","idempotency_key":"x"}`},
	} {
		diagnosticResult(t, call(t, session, v.name, json.RawMessage(v.raw)), "invalid_arguments", false)
	}
}

func TestProjectOwnerSettlementExplicitAbandonmentArguments(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer server.Close()
	identity := localContext()
	identity.ServerURL = server.URL
	session := reviewControlsStdio(t, profiles(t, map[string]profile.Context{"chosen": identity}, "missing-settlement-token"), "chosen")
	listed, err := allDiscoveredTools(t, session)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range listed.Tools {
		if tool.Name == "review_attempt_settle" {
			found = true
			data, _ := json.Marshal(tool.InputSchema)
			var schema struct {
				Properties map[string]map[string]any `json:"properties"`
				Required   []string                  `json:"required"`
			}
			if json.Unmarshal(data, &schema) != nil || schema.Properties["external_action_stopped"]["type"] != "boolean" {
				t.Fatal("boolean schema missing")
			}
			if _, exists := schema.Properties["external_action_stopped"]["const"]; exists {
				t.Fatal("schema still forbids explicit abandonment")
			}
			required := false
			for _, field := range schema.Required {
				if field == "external_action_stopped" {
					required = true
				}
			}
			if !required || !strings.Contains(tool.Description, "abandon") || !strings.Contains(tool.Description, "does not stop") {
				t.Fatal("missing explicit abandonment boundary")
			}
		}
	}
	if !found {
		t.Fatal("missing existing settlement tool")
	}
	base := map[string]any{"attempt_id": "review_attempt_" + strings.Repeat("a", 32), "expected_revision": 3, "expected_repository_id": 801, "expected_head_sha": strings.Repeat("b", 40), "expected_external_id": "123456789", "reason": "Explicitly abandon original request", "evidence_reference": "operator-decision", "idempotency_key": "settle"}
	for _, value := range []bool{true, false} {
		base["external_action_stopped"] = value
		diagnosticResult(t, call(t, session, "review_attempt_settle", base), "credential_unreadable", false)
	}
	for _, value := range []any{nil, "false", 0} {
		base["external_action_stopped"] = value
		diagnosticResult(t, call(t, session, "review_attempt_settle", base), "invalid_arguments", false)
	}
	delete(base, "external_action_stopped")
	diagnosticResult(t, call(t, session, "review_attempt_settle", base), "invalid_arguments", false)
	if requests.Load() != 0 {
		t.Fatal("local admission reached HTTP")
	}
}

func TestInboxAcknowledgementReplaysAcrossAdapters(t *testing.T) {
	for _, cliFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("cli-first=%v", cliFirst), func(t *testing.T) {
			f := mutationFixture(t)
			service := httptest.NewServer(f.handler)
			defer service.Close()
			sender := connect(t, f.adapter(t, service.URL, f.sender), "")
			recipient := connect(t, f.adapter(t, service.URL, f.recipient), "")
			profilePath := profiles(t, map[string]profile.Context{"chosen": {
				ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.recipient,
			}}, f.credential)

			var message client.MessageReceipt
			decodeResult(t, call(t, sender, "inbox_send", map[string]any{"idempotency_key": "send", "recipient_worker_id": f.recipient, "body": "cross-adapter ACK"}), &message)
			mcpAck := func() (got client.MessageReceipt) {
				decodeResult(t, call(t, recipient, "inbox_ack", map[string]any{"idempotency_key": "ack", "message_id": message.ID}), &got)
				return got
			}
			cliAck := func() (got client.MessageReceipt) {
				var out, diagnostic bytes.Buffer
				args := []string{"--profiles-file", profilePath, "--profile", "chosen", "inbox", "ack", message.ID, "--key", "ack"}
				if code := cli.RunContext(t.Context(), args, nil, &out, &diagnostic); code != cli.ExitSuccess {
					t.Fatalf("CLI ACK exited %d: %s", code, diagnostic.String())
				}
				if err := json.Unmarshal(out.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				return got
			}

			var first, replay client.MessageReceipt
			if cliFirst {
				first, replay = cliAck(), mcpAck()
			} else {
				first, replay = mcpAck(), cliAck()
			}
			if first.Outcome != "acknowledged" || replay != first {
				t.Fatalf("expected the original acknowledgement receipt on replay: first=%+v replay=%+v", first, replay)
			}
		})
	}
}

func TestProjectListContinuesWithArchiveFilterAcrossAdapters(t *testing.T) {
	f := mutationFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/projects" {
			f.handler.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		if r.Method != "GET" || q.Get("include_archived") != "true" || q.Get("cursor") != "next.page" || q.Get("limit") != "100" {
			t.Errorf("project continuation lost its filter or cursor: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.ProjectList{Items: []client.ProjectSummary{{ID: "project_tail", Handle: "tail", Name: "Tail", RepositoryID: 2, Repository: "owner/tail"}}})
	}))
	defer server.Close()
	t.Run("MCP", func(t *testing.T) {
		session := connect(t, f.adapter(t, server.URL, f.sender), "")
		var page client.ProjectList
		decodeResult(t, call(t, session, "project_list", map[string]any{"include_archived": true, "cursor": "next.page"}), &page)
		if len(page.Items) != 1 || page.Items[0].ID != "project_tail" {
			t.Fatalf("MCP page: %+v", page)
		}
	})
	t.Run("CLI", func(t *testing.T) {
		path := profiles(t, map[string]profile.Context{"chosen": {
			ServerURL: server.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender,
		}}, f.credential)
		var out, diagnostic bytes.Buffer
		args := []string{"--profiles-file", path, "--profile", "chosen", "projects", "list", "--archived", "--cursor", "next.page"}
		if code := cli.RunContext(t.Context(), args, nil, &out, &diagnostic); code != cli.ExitSuccess || !strings.Contains(out.String(), "project_tail") {
			t.Fatalf("CLI page exited %d: %s %s", code, out.String(), diagnostic.String())
		}
	})
}

func TestProjectOwnerSDKRepositorySetBound(t *testing.T) {
	f := mutationFixture(t)
	handler := server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	service := httptest.NewServer(handler)
	defer service.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(f.admin), 0600); err != nil {
		t.Fatal(err)
	}
	identity := profile.Context{Profile: "owner", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	session := reviewControlsStdio(t, profiles(t, map[string]profile.Context{"owner": identity}, tokenFile), "owner")
	args := map[string]any{"repository": "neworg/repository", "idempotency_key": "rename"}
	var receipt, again client.ProjectRepositoryReceipt
	decodeResult(t, call(t, session, "project_repository_set", args), &receipt)
	if receipt.ID != f.project || receipt.Repository != "neworg/repository" || receipt.Outcome != "updated" {
		t.Fatal(receipt)
	}
	decodeResult(t, call(t, session, "project_repository_set", args), &again)
	if again != receipt {
		t.Fatal(again)
	}
	diagnosticResult(t, call(t, session, "project_repository_set", map[string]any{"repository": "owner/..", "idempotency_key": "bad"}), "invalid_arguments", false)
}
