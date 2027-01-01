package client_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestProjectOwnerClientActualScopedManagement(t *testing.T) {
	f := newMutationFixture(t)
	if err := reviewexec.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	engine, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "owner-capability", Provider: "synthetic", Account: "fixture", Channels: []string{"cli", "hosted"}}}, reviewexec.WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	engine.Register(mux)
	f.handler = mux
	service := httptest.NewServer(f.handler)
	defer service.Close()
	grant := func(token string, p []string) string {
		sum := sha256.Sum256([]byte(token))
		return f.call(t, "POST", "/api/v1/projects/"+f.project+"/credentials", f.admin, f.sender, map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "any_worker": slices.Contains(p, "write") && !slices.Contains(p, "manage"), "permissions": p})["id"].(string)
	}
	const ownerToken = "synthetic-private-manager-token"
	grant(ownerToken, []string{"manage"})
	grant("synthetic-writer-token", []string{"read", "write"})
	grant("synthetic-reader-token", []string{"read"})
	owner := f.newClient(t, ownerToken, f.sender, service.URL)
	writer := f.newClient(t, "synthetic-writer-token", f.sender, service.URL)
	reader := f.newClient(t, "synthetic-reader-token", f.sender, service.URL)
	policy := client.ConfigureReviewPolicyRequest{PausedChannels: []string{}, RequiredChannels: []string{"cli", "hosted"}, MaxReviewFiles: 99, RoundDefaults: &client.ReviewRoundDefaults{Hosted: client.ReviewRoundBounds{Minimum: 2, Maximum: 5}, CLI: client.ReviewRoundBounds{Minimum: 0, Maximum: 8}}}
	_, err = writer.ConfigureReviewPolicy(t.Context(), "writer-policy", policy)
	checkError(t, err, "forbidden")
	first, err := owner.ConfigureReviewPolicy(t.Context(), "owner-policy", policy)
	if err != nil || first.Revision != 1 {
		t.Fatal(first, err)
	}
	replay, err := owner.ConfigureReviewPolicy(t.Context(), "owner-policy", policy)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal(replay, err)
	}
	record, err := reader.ReviewPolicy(t.Context())
	if err != nil || record.Policy.MaxReviewFiles != 99 || record.ProjectID != f.project || !reflect.DeepEqual(record.Policy.RoundDefaults, policy.RoundDefaults) {
		t.Fatal(record, err)
	}
	_, err = owner.ConfigureReviewPolicy(t.Context(), "stale-policy", policy)
	checkError(t, err, "review_conflict")
	initial := client.ConfigureReviewExecutionRequest{CapabilityID: "owner-capability", Mode: "independent", Queue: []int64{2}, Channels: []string{"cli", "hosted"}}
	f.call(t, "POST", "/api/v1/projects/"+f.project+"/reviews/execution/configuration", f.admin, f.sender, initial)
	config := client.ConfigureReviewExecutionRequest{ExpectedRevision: 1, CapabilityID: "owner-capability", Mode: "independent", QueueSortMode: "manual", Queue: []int64{2}, Channels: []string{"cli", "hosted"}}
	_, err = writer.ConfigureReviewExecution(t.Context(), "writer-execution", config)
	checkError(t, err, "forbidden")
	configured, err := owner.ConfigureReviewExecution(t.Context(), "owner-execution", config)
	if err != nil || configured.Revision != 2 {
		t.Fatalf("configuration: %+v error: %#v", configured, err)
	}
	current, err := reader.ReviewExecution(t.Context())
	if err != nil || current.Queue == nil || len(current.Queue) != 1 || current.QueueSortMode != "manual" {
		t.Fatal(current, err)
	}
	worker, err := writer.CreateWorker(t.Context(), "create-inspector", client.CreateWorkerRequest{Name: "Inspector"})
	if err != nil || worker.Outcome != "created" {
		t.Fatal(worker, err)
	}
	_, err = reader.CreateWorker(t.Context(), "read-create", client.CreateWorkerRequest{Name: "Denied"})
	checkError(t, err, "forbidden")
	digest := sha256.Sum256([]byte("synthetic-new-nonadmin-token"))
	newGrant, err := owner.GrantProjectCredential(t.Context(), "create-grant", client.GrantProjectCredentialRequest{TokenSHA256: hex.EncodeToString(digest[:]), Permissions: []string{"read"}})
	if err != nil || newGrant.PrincipalID == "" {
		t.Fatal(newGrant, err)
	}
	update := client.UpdateProjectCredentialRequest{ExpectedPermissions: []string{"read"}, Permissions: []string{"manage"}}
	changed, err := owner.UpdateProjectCredential(t.Context(), "update-grant", newGrant.ID, update)
	if err != nil || !reflect.DeepEqual(changed.Permissions, []string{"read", "write", "manage"}) {
		t.Fatal(changed, err)
	}
	_, err = owner.UpdateProjectCredential(t.Context(), "stale-grant", newGrant.ID, update)
	checkError(t, err, "credential_permissions_changed")
	var mismatch *client.Error
	if !errors.As(err, &mismatch) || mismatch.Details == nil {
		t.Fatal("permission guard lost current set", err)
	}
	revoked, err := owner.RevokeProjectCredential(t.Context(), "revoke-grant", newGrant.ID)
	if err != nil || revoked.Outcome != "revoked" {
		t.Fatal(revoked, err)
	}
	other := f.call(t, "POST", "/api/v1/projects", f.admin, "", map[string]any{"name": "other", "repository": "owner/other"})["id"].(string)
	otherDigest := sha256.Sum256([]byte("other-project-credential"))
	foreign := f.call(t, "POST", "/api/v1/projects/"+other+"/credentials", f.admin, "", map[string]any{"token_sha256": hex.EncodeToString(otherDigest[:]), "permissions": []string{"read"}})["id"].(string)
	_, err = owner.RevokeProjectCredential(t.Context(), "foreign-revoke", foreign)
	var unavailable *client.Error
	if !errors.As(err, &unavailable) || unavailable.Status != 404 {
		t.Fatal(err)
	}
}

func TestOwnerClientLocalValidation(t *testing.T) {
	c := &client.Client{}
	for _, invoke := range []func() error{
		func() error {
			_, e := c.ConfigureReviewPolicy(t.Context(), "k", client.ConfigureReviewPolicyRequest{PausedChannels: []string{}})
			return e
		},
		func() error {
			_, e := c.ConfigureReviewExecution(t.Context(), "k", client.ConfigureReviewExecutionRequest{CapabilityID: "x", Mode: "independent", Channels: []string{"cli"}})
			return e
		},

		func() error {
			_, e := c.GrantProjectCredential(t.Context(), "k", client.GrantProjectCredentialRequest{TokenSHA256: "raw credential", Permissions: []string{"manage"}})
			return e
		},
		func() error {
			_, e := c.CreateWorker(t.Context(), "k", client.CreateWorkerRequest{Name: " padded "})
			return e
		},
	} {
		if err := invoke(); err == nil {
			t.Fatal("invalid management input reached service")
		}
	}
}

func TestOwnerCredentialConflictFiltersPrivateDetails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		write(w, 409, map[string]any{"request_id": "request-one", "error": map[string]any{"code": "credential_permissions_changed", "message": "PRIVATE narrative", "details": map[string]any{"credential_id": "credential-one", "current_permissions": []string{"read", "write"}, "private_evidence": "PRIVATE evidence"}}})
	}))
	defer server.Close()
	c := newClient(t, server)
	_, err := c.UpdateProjectCredential(t.Context(), "guarded-access", "credential-one", client.UpdateProjectCredentialRequest{ExpectedPermissions: []string{"read"}, Permissions: []string{"manage"}})
	var e *client.Error
	if !errors.As(err, &e) || e.Code != "credential_permissions_changed" || !strings.Contains(e.Action, "returned current_permissions") {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(e.Details)
	if strings.Contains(string(raw), "PRIVATE") || !strings.Contains(string(raw), "current_permissions") {
		t.Fatal(string(raw))
	}
}

func TestEffectiveReviewPolicyClientAcceptsConfiguredAndUnconfigured(t *testing.T) {
	const unconfigured = `{"project_id":"project-one","state":"unconfigured"}`
	const configured = `{"project_id":"project-one","revision":1,"actor_id":"worker-one","recorded_at":"2026-10-15T00:00:00Z","policy":{"paused_channels":[],"required_channels":["cli","hosted"],"max_review_files":99},"effective_round_defaults":{"mode":"legacy","fallback":{"hosted":{"minimum":1,"maximum":5},"cli":{"minimum":1,"maximum":8}}}}`
	for _, tc := range []struct {
		name, body, state string
	}{
		{"unconfigured", unconfigured, "unconfigured"},
		{"configured", configured, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/api/v1/instance") {
					handshake(w)
					return
				}
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/api/v1/projects/project-one/reviews/policy") || r.URL.RawQuery != "view=effective_round_defaults" {
					t.Error("unexpected effective-policy request")
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			v, err := newClient(t, server).ReadEffectiveReviewPolicy(t.Context())
			if err != nil || v.ProjectID != "project-one" || v.State != tc.state {
				t.Fatalf("policy: %+v, %v", v, err)
			}
			if tc.state == "" && (v.Revision != 1 || v.EffectiveRoundDefaults == nil || v.EffectiveRoundDefaults.Mode != "legacy") {
				t.Fatalf("configured fields not preserved: %+v", v)
			}
			var expected, actual map[string]any
			if err := json.Unmarshal([]byte(tc.body), &expected); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(got, &actual); err != nil || !reflect.DeepEqual(actual, expected) {
				t.Fatalf("changed JSON shape: %s (%v)", got, err)
			}
		})
	}
}

func TestProjectOwnerClientRepositorySetReceipt(t *testing.T) {
	f := newMutationFixture(t)
	handler := server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	service := httptest.NewServer(handler)
	defer service.Close()
	c := f.newClient(t, f.admin, f.sender, service.URL)
	receipt, err := c.FollowProjectRepository(t.Context(), "rename", "neworg/repository")
	if err != nil || receipt.ID != f.project || receipt.PreviousRepository != "owner/repository" || receipt.Repository != "neworg/repository" || receipt.Outcome != "updated" {
		t.Fatal(receipt, err)
	}
	again, err := c.FollowProjectRepository(t.Context(), "rename", "neworg/repository")
	if err != nil || again != receipt {
		t.Fatal(again, err)
	}
	if _, err = c.FollowProjectRepository(t.Context(), "bad", "owner/.."); err == nil {
		t.Fatal("dot segment accepted")
	}
}

func TestProjectHandleClientRepositoryAndWakeReceipts(t *testing.T) {
	f := newMutationFixture(t)
	handle, err := f.store.ProjectHandle(t.Context(), f.project)
	if err != nil || handle == f.project {
		t.Fatal("fixture must provide a distinct stable handle", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	})))
	jobs.Register(mux, f.store)
	var foreign atomic.Bool
	var lookupUnavailable atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if lookupUnavailable.Load() && r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/"+handle {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		field := ""
		if strings.HasSuffix(r.URL.Path, "/repository") {
			field = "id"
		} else if strings.HasSuffix(r.URL.Path, "/credentials") || strings.HasSuffix(r.URL.Path, "/wake/report") {
			field = "project_id"
		}
		if field == "" || !foreign.Load() {
			mux.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var response map[string]any
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &response) != nil {
			t.Errorf("unexpected scoped response: %d %s", rec.Code, rec.Body.String())
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		response[field] = "foreign-project"
		write(w, http.StatusOK, response)
	}))
	defer service.Close()
	c, err := client.New(t.Context(), profile.Binding{Context: profile.Context{
		Profile: "handle-receipts", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: handle, WorkerID: f.sender,
	}, CredentialFile: f.tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	receipt, err := c.FollowProjectRepository(t.Context(), "handle-rename", "neworg/repository")
	if err != nil || receipt.ID != f.project || receipt.Outcome != "updated" {
		t.Fatal("handle repository receipt not accepted", receipt, err)
	}
	replay, err := c.FollowProjectRepository(t.Context(), "handle-rename", "neworg/repository")
	if err != nil || replay != receipt {
		t.Fatal("same-key handle retry changed receipt", replay, err)
	}
	report, err := c.FleetWakeReport(t.Context(), client.FleetWakeReportOptions{})
	if err != nil || report.ProjectID != f.project || c.Identity().ProjectID != handle {
		t.Fatal("handle report did not preserve binding", report, err)
	}

	grantRequest := client.GrantProjectCredentialRequest{TokenSHA256: strings.Repeat("a", 64), Permissions: []string{"read"}}
	granted, err := c.GrantProjectCredential(t.Context(), "handle-grant", grantRequest)
	if err != nil || granted.ProjectID != f.project {
		t.Fatal("valid handle grant receipt", err)
	}
	if _, err = c.UpdateProjectCredential(t.Context(), "handle-update", granted.ID, client.UpdateProjectCredentialRequest{ExpectedPermissions: []string{"read"}, Permissions: []string{"read", "write"}, AnyWorker: true}); err != nil {
		t.Fatal("valid handle update receipt", err)
	}
	// A login remains available to add back only while another grant survives.
	other := f.call(t, "POST", "/api/v1/projects", f.admin, "", map[string]any{"name": "other", "repository": "owner/other"})["id"].(string)
	f.call(t, "POST", "/api/v1/projects/"+other+"/credentials/"+granted.ID, f.admin, "", map[string]any{"permissions": []string{"read"}})
	if _, err = c.RevokeProjectCredential(t.Context(), "handle-revoke", granted.ID); err != nil {
		t.Fatal("valid handle revoke receipt", err)
	}
	if _, err = c.AddProjectCredential(t.Context(), "handle-add", granted.ID, client.AddProjectCredentialRequest{Permissions: []string{"read"}}); err != nil {
		t.Fatal("valid handle regrant receipt", err)
	}
	if _, err = c.ArchiveProject(t.Context(), "handle-archive"); err != nil {
		t.Fatal("valid handle archive receipt", err)
	}
	if _, err = c.RestoreProject(t.Context(), "handle-restore"); err != nil {
		t.Fatal("valid handle restore receipt", err)
	}
	if c.Identity().ProjectID != handle {
		t.Fatal("grant changed the selected project binding")
	}
	lookupUnavailable.Store(true)
	failedReport, err := c.FleetWakeReport(t.Context(), client.FleetWakeReportOptions{})
	var lookupErr *client.Error
	if !errors.As(err, &lookupErr) || lookupErr.Code != "service_unavailable" || lookupErr.OutcomeUnknown || failedReport.ProjectID != "" {
		t.Fatal("report lookup failure must retain its read error", failedReport, err)
	}
	_, err = c.FollowProjectRepository(t.Context(), "handle-rename", "neworg/repository")
	var lookupUnknown *client.Error
	if !errors.As(err, &lookupUnknown) || lookupUnknown.Code != "invalid_response" || !lookupUnknown.OutcomeUnknown {
		t.Fatal("mutation lookup failure must retain uncertain outcome", err)
	}
	lookupUnavailable.Store(false)

	foreign.Store(true)
	_, grantErr := c.GrantProjectCredential(t.Context(), "handle-grant", grantRequest)
	var uncertain *client.Error
	if !errors.As(grantErr, &uncertain) || uncertain.Code != "invalid_response" || !uncertain.OutcomeUnknown {
		t.Fatal("foreign grant receipt did not retain uncertainty", grantErr)
	}
	_, err = c.FollowProjectRepository(t.Context(), "handle-rename", "neworg/repository")
	var unknown *client.Error
	if !errors.As(err, &unknown) || unknown.Code != "invalid_response" || !unknown.OutcomeUnknown {
		t.Fatal("foreign mutation receipt did not preserve uncertain outcome", err)
	}
	_, err = c.FleetWakeReport(t.Context(), client.FleetWakeReportOptions{})
	checkError(t, err, "invalid_response")
}

func TestProjectOwnerGrantChecksBoundWorkerReceipt(t *testing.T) {
	for _, tc := range []struct{ sent, got string }{{"worker-one", ""}, {"worker-one", "worker-two"}, {"", "worker-two"}} {
		t.Run(tc.sent+"-"+tc.got, func(t *testing.T) {
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				var body client.GrantProjectCredentialRequest
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ConnectorWorkerID != tc.sent {
					t.Error("wrong worker in grant request")
				}
				write(w, http.StatusOK, client.ProjectCredentialReceipt{ID: "credential-one", PrincipalID: "principal-one", ProjectID: "project-one", Outcome: "granted", ConnectorWorkerID: tc.got})
			}))
			defer service.Close()
			c := newClient(t, service)
			_, err := c.GrantProjectCredential(t.Context(), "worker-check", client.GrantProjectCredentialRequest{TokenSHA256: strings.Repeat("a", 64), Permissions: []string{"read"}, ConnectorWorkerID: tc.sent})
			var problem *client.Error
			if !errors.As(err, &problem) || problem.Code != "invalid_response" || !problem.OutcomeUnknown {
				t.Fatalf("mismatched worker receipt: %v", err)
			}
		})
	}
}
