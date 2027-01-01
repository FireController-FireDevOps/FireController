package mcpadapter_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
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
	var originalWorker client.WorkerCreateReceipt
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/workers") && lose.Swap(false) {
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, r)
			if rec.Code != 200 {
				t.Error(rec.Code, rec.Body.String())
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &originalWorker); err != nil {
				t.Error(err)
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
	var policy client.ReviewRequestReceipt
	decodeResult(t, call(t, session, "review_policy_configure", map[string]any{"expected_revision": 0, "paused_channels": []string{}, "required_channels": []string{"cli", "hosted"}, "max_review_files": 100, "round_defaults": map[string]any{"hosted": map[string]any{"minimum": 2, "maximum": 5}, "cli": map[string]any{"minimum": 0, "maximum": 8}}, "idempotency_key": "policy"}), &policy)
	var current client.ReviewPolicyRecord
	decodeResult(t, call(t, session, "review_policy_read", nil), &current)
	var effective client.EffectiveReviewPolicyRecord
	decodeResult(t, call(t, session, "review_policy_read", map[string]any{"include_effective_round_defaults": true}), &effective)
	if effective.EffectiveRoundDefaults == nil || effective.EffectiveRoundDefaults.Mode != "fixed" ||
		effective.EffectiveRoundDefaults.Fallback.CLI.Maximum != 8 || effective.RoundSizeTiers != nil {
		t.Fatal(effective)
	}

	if current.Revision != policy.Revision || current.Policy.MaxReviewFiles != 100 || current.Policy.RoundDefaults == nil || current.Policy.RoundDefaults.Hosted.Maximum != 5 || current.Policy.RoundDefaults.CLI.Maximum != 8 {
		t.Fatal(current)
	}
	var configured client.ReviewRequestReceipt
	decodeResult(t, call(t, session, "review_execution_configure", map[string]any{"expected_revision": 1, "capability_id": "sdk-capability", "mode": "independent", "queue": []int{2, 4}, "channels": []string{"cli", "hosted"}, "paused": false, "queue_sort_mode": "manual", "idempotency_key": "execution"}), &configured)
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
	create := map[string]any{"name": "SDK Inspector", "idempotency_key": "create-worker"}
	lose.Store(true)
	diagnosticResult(t, call(t, session, "worker_create", create), "invalid_response", true)
	var worker client.WorkerCreateReceipt
	decodeResult(t, call(t, session, "worker_create", create), &worker)
	if worker.Outcome != "created" || !reflect.DeepEqual(worker, originalWorker) {
		t.Fatal(worker)
	}
	for i := 0; i < 2; i++ {
		setup("POST", "/api/v1/projects/"+f.project+"/messages", map[string]any{"recipient_worker_id": f.recipient, "body": "Synthetic selected inbox"})
	}
	var inbox client.Page[client.InboxItem]
	decodeResult(t, call(t, session, "inbox_list", map[string]any{"worker_id": f.recipient, "limit": 1}), &inbox)
	if len(inbox.Items) != 1 || !inbox.HasMore || inbox.Items[0].RecipientWorkerID != f.recipient {
		t.Fatal(inbox)
	}
	diagnosticResult(t, call(t, session, "inbox_list", map[string]any{"worker_id": f.sender, "limit": 1, "cursor": inbox.Cursor}), "validation_failed", false)
	var bound client.ProjectCredentialReceipt
	decodeResult(t, call(t, session, "project_credential_grant", map[string]any{"token_sha256": strings.Repeat("b", 64), "permissions": []string{"read"}, "connector_worker_id": f.sender, "idempotency_key": "bound-grant"}), &bound)
	if bound.ConnectorWorkerID != f.sender || bound.ID == "" {
		t.Fatal("connector worker missing from receipt")
	}
	newDigest := sha256.Sum256([]byte("new-private-sdk-credential"))
	var grant client.ProjectCredentialReceipt
	decodeResult(t, call(t, session, "project_credential_grant", map[string]any{"token_sha256": hex.EncodeToString(newDigest[:]), "permissions": []string{"read"}, "idempotency_key": "grant"}), &grant)
	var update client.ProjectCredentialUpdateReceipt
	decodeResult(t, call(t, session, "project_credential_update", map[string]any{"credential_id": grant.ID, "expected_permissions": []string{"read"}, "permissions": []string{"manage"}, "idempotency_key": "update"}), &update)
	if len(update.Permissions) != 3 {
		t.Fatal(update)
	}
	stale := diagnosticResult(t, call(t, session, "project_credential_update", map[string]any{"credential_id": grant.ID, "expected_permissions": []string{"read"}, "permissions": []string{"manage"}, "idempotency_key": "stale-update"}), "credential_permissions_changed", false)
	details, ok := stale.Details.(map[string]any)
	if !strings.Contains(stale.Action, "returned current_permissions") || !ok || !reflect.DeepEqual(details["current_permissions"], []any{"read", "write", "manage"}) {
		t.Fatal(stale)
	}
	var revoke client.ProjectCredentialReceipt
	decodeResult(t, call(t, session, "project_credential_revoke", map[string]any{"credential_id": grant.ID, "idempotency_key": "revoke"}), &revoke)
	if revoke.Outcome != "revoked" {
		t.Fatal(revoke)
	}
}

func TestProjectOwnerSDKInvalidBeforeCredentials(t *testing.T) {
	identity := localContext()
	session := reviewControlsStdio(t, profiles(t, map[string]profile.Context{"chosen": identity}, "missing-owner-token"), "chosen")
	for _, v := range []struct{ name, raw string }{
		{"inbox_snapshot", `{"worker_id":"other"}`},
		{"inbox_ack", `{"message_id":"msg-one","worker_id":"","idempotency_key":"x"}`},
		{"review_policy_configure", `{"expected_revision":0,"paused_channels":[],"required_channels":["cli"],"idempotency_key":"x"}`},
		{"review_policy_configure", `{"expected_revision":0,"paused_channels":[],"required_channels":["cli"],"max_review_files":0,"round_defaults":null,"idempotency_key":"x"}`},
		{"review_policy_configure", `{"expected_revision":0,"paused_channels":[],"required_channels":["cli"],"max_review_files":0,"round_defaults":{"hosted":{"minimum":2,"maximum":1},"cli":{"minimum":0,"maximum":8}},"idempotency_key":"x"}`},
		{"review_policy_configure", `{"expected_revision":0,"paused_channels":[],"required_channels":["cli"],"max_review_files":0,"round_defaults":{"hosted":{"minimum":2,"maximum":5},"cli":{"maximum":8}},"idempotency_key":"x"}`},
		{"review_execution_configure", `{"expected_revision":0,"capability_id":"x","mode":"independent","queue":[],"channels":["cli"],"idempotency_key":"x"}`},
		{"worker_create", `{"name":" padded ","idempotency_key":"x"}`},
		{"project_credential_grant", `{"token":"raw secret","permissions":["manage"],"idempotency_key":"x"}`},
		{"project_credential_update", `{"credential_id":"credential-one","expected_permissions":["read"],"permissions":null,"idempotency_key":"x"}`},
		{"project_credential_revoke", `{"credential_id":"bad/id","idempotency_key":"x"}`},
	} {
		diagnosticResult(t, call(t, session, v.name, json.RawMessage(v.raw)), "invalid_arguments", false)
	}
}

func TestInboxAcknowledgementOwnRecipientFormsReplay(t *testing.T) {
	for _, explicitFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(explicitFirst), func(t *testing.T) {
			f := mutationFixture(t)
			service := httptest.NewServer(f.handler)
			defer service.Close()
			sender := connect(t, f.adapter(t, service.URL, f.sender), "")
			recipient := connect(t, f.adapter(t, service.URL, f.recipient), "")
			var message client.MessageReceipt
			decodeResult(t, call(t, sender, "inbox_send", map[string]any{"idempotency_key": "send", "recipient_worker_id": f.recipient, "body": "ack forms"}), &message)
			args := map[string]any{"idempotency_key": "ack", "message_id": message.ID}
			if explicitFirst {
				args["worker_id"] = f.recipient
			}
			var first, replay client.MessageReceipt
			decodeResult(t, call(t, recipient, "inbox_ack", args), &first)
			if explicitFirst {
				delete(args, "worker_id")
			} else {
				args["worker_id"] = f.recipient
			}
			decodeResult(t, call(t, recipient, "inbox_ack", args), &replay)
			if first != replay {
				t.Fatalf("equivalent forms changed receipt: %v != %v", first, replay)
			}
			args["worker_id"] = f.sender
			// Another recipient remains a distinct, unauthorized request, not a receipt replay.
			diagnosticResult(t, call(t, recipient, "inbox_ack", args), "forbidden", false)
		})
	}
}

func TestInboxAcknowledgementExplicitSelfReplaysAcrossAdapters(t *testing.T) {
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
				decodeResult(t, call(t, recipient, "inbox_ack", map[string]any{"idempotency_key": "ack", "message_id": message.ID, "worker_id": f.recipient}), &got)
				return got
			}
			cliAck := func() (got client.MessageReceipt) {
				var out, diagnostic bytes.Buffer
				args := []string{"--profiles-file", profilePath, "--profile", "chosen", "inbox", "ack", message.ID, "--worker", f.recipient, "--key", "ack"}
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

func TestProjectListContinuesSharedHandlesAcrossAdapters(t *testing.T) {
	f := mutationFixture(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/credentials") {
			f.handler.ServeHTTP(w, r)
			return
		}
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/projects/"+f.project+"/credentials" || r.URL.RawQuery != "credential_id=shared&cursor=part.two" {
			t.Errorf("shared handles request changed: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"shared","kind":"personal","permissions":["read"],"other_projects":["last"]}]}`))
	}))
	defer server.Close()
	check := func(page client.ProjectCredentialList) {
		t.Helper()
		if len(page.Items) != 1 || page.Items[0].ID != "shared" || !reflect.DeepEqual(page.Items[0].OtherProjects, []string{"last"}) || page.Cursor != "" || page.Items[0].OtherProjectsCursor != "" {
			t.Fatalf("shared projects: %+v", page)
		}
	}
	session := connect(t, f.adapter(t, server.URL, f.sender), "")
	var page client.ProjectCredentialList
	decodeResult(t, call(t, session, "project_credentials_list", map[string]any{"credential_id": "shared", "cursor": "part.two"}), &page)
	check(page)
	diagnosticResult(t, call(t, session, "project_credentials_list", map[string]any{"credential_id": "shared"}), "invalid_arguments", false)
	path := profiles(t, map[string]profile.Context{"chosen": {ServerURL: server.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}}, f.credential)
	var out, diagnostic bytes.Buffer
	args := []string{"--profiles-file", path, "--profile", "chosen", "credentials", "list", "--credential-id", "shared", "--cursor", "part.two"}
	var cliPage client.ProjectCredentialList
	if code := cli.RunContext(t.Context(), args, nil, &out, &diagnostic); code != cli.ExitSuccess || json.Unmarshal(out.Bytes(), &cliPage) != nil {
		t.Fatalf("CLI page exited %d: %s", code, diagnostic.String())
	}
	check(cliPage)
	if calls.Load() != 2 {
		t.Fatal("expected exactly one request per adapter")
	}
}
