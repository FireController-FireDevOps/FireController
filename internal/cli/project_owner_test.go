package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestProjectOwnerCLIExistingOperationsAndPrivateCredentialHash(t *testing.T) {
	f, project, worker := reviewExecutionFixture(t, true)
	const rawToken = "synthetic-private-delegated-token"
	var leaked bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		if bytes.Contains(body, []byte(rawToken)) {
			leaked = true
		}
		if strings.Contains(r.URL.RawQuery, rawToken) {
			leaked = true
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	profiles := mutationProfiles(t, f, server.URL, map[string][2]string{"owner": {project, worker}})
	invoke := func(args ...string) string {
		t.Helper()
		code, out, stderr := mutationInvoke(t, profiles, "owner", args...)
		if code != 0 || stderr != "" || strings.Contains(out, rawToken) || strings.Contains(stderr, rawToken) {
			t.Fatal(code, out, stderr)
		}
		return out
	}
	file := func(name string, value any) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), name)
		b, _ := json.Marshal(value)
		if os.WriteFile(p, b, 0600) != nil {
			t.Fatal("private request fixture")
		}
		return p
	}
	invoke("settings", "set", settingsmodel.MaxReviewFiles, "88", "--project", "--expect-revision", "1", "--key", "policy-files")
	invoke("settings", "set", settingsmodel.RoundDefaults, `{"hosted":{"minimum":2,"maximum":5},"cli":{"minimum":0,"maximum":8}}`, "--project", "--expect-revision", "2", "--key", "policy-rounds")
	var current client.ReviewPolicyRecord
	if json.Unmarshal([]byte(invoke("reviews", "policy")), &current) != nil || current.Revision != 3 || current.Policy.MaxReviewFiles != 88 || current.Policy.RoundDefaults == nil || current.Policy.RoundDefaults.Hosted.Maximum != 5 || current.Policy.RoundDefaults.CLI.Minimum != 0 {
		t.Fatal(current)
	}
	executionFile := file("execution.json", client.ConfigureReviewExecutionRequest{ExpectedRevision: 1, CapabilityID: "fixture", Mode: "independent", Queue: []int64{2}, Channels: []string{"cli", "hosted"}})
	invoke("reviews", "execution-configure", "--file", executionFile, "--key", "execution-change")
	var created client.WorkerCreateReceipt
	if json.Unmarshal([]byte(invoke("workers", "create", "--worker-type", "permanent", "--name", "CLI Inspector", "--key", "create-worker")), &created) != nil || created.ID == "" {
		t.Fatal(created)
	}
	spawnArgs := []string{"workers", "spawn", "--key", "spawn-cli-worker", "--name", "Launched worker",
		"--role-brief", "Handle the assigned task.", "--title", "CLI launch", "--brief", "Implement the task.",
		"--host", "fixture-host", "--kind", "claude", "--permission-mode", "acceptEdits"}
	if code, out, stderr := mutationInvoke(t, profiles, "owner", spawnArgs...); code != cli.ExitUsage || out != "" || !strings.Contains(stderr, workerspawn.ModelRequired) {
		t.Fatalf("spawn without a model: %d, %s, %s", code, out, stderr)
	}
	spawnArgs = append(spawnArgs, "--model", "fixture-model")
	if code, out, stderr := mutationInvoke(t, profiles, "owner", spawnArgs...); code != cli.ExitUsage || out != "" || !strings.Contains(stderr, workerspawn.EffortRequired) {
		t.Fatalf("spawn without an effort: %d, %s, %s", code, out, stderr)
	}
	spawnArgs = append(spawnArgs, "--effort", "high")
	if code, out, stderr := mutationInvoke(t, profiles, "owner", spawnArgs...); code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "--worker-type") {
		t.Fatalf("spawn without a worker type: %d, %s, %s", code, out, stderr)
	}
	spawnArgs = append(spawnArgs, "--worker-type", "temporary")
	if code, out, stderr := mutationInvoke(t, profiles, "owner", append(slices.Clone(spawnArgs), "--cwd", "/former/checkout")...); code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "invalid_arguments") {
		t.Fatalf("retired spawn flag accepted: %d, %s, %s", code, out, stderr)
	}
	var spawned, replayed workerspawn.Receipt
	if err := json.Unmarshal([]byte(invoke(spawnArgs...)), &spawned); err != nil || spawned.State != "pending" {
		t.Fatalf("spawn: %+v, %v", spawned, err)
	}
	if err := json.Unmarshal([]byte(invoke(spawnArgs...)), &replayed); err != nil || spawned != replayed {
		t.Fatalf("spawn replay: %+v, %v", replayed, err)
	}

	spawnedProfiles := mutationProfiles(t, f, server.URL, map[string][2]string{"spawned": {project, spawned.WorkerID}})
	if code, out, stderr := mutationInvoke(t, spawnedProfiles, "spawned", "workers", "wake-claim", "--kind", spawned.Kind, "--host", spawned.Host, "--target", "01a1fb81-dc7a-7f33-bdee-000000000009", "--key", "claim-startup"); code != cli.ExitSuccess {
		t.Fatal(code, out, stderr)
	}
	started := mutationSuccess(t, spawnedProfiles, "spawned", "workers", "startup-receipt", spawned.LaunchID, "--key", "confirm-startup")
	if started["id"] != spawned.LaunchID || started["outcome"] != "updated" {
		t.Fatal(started)
	}

	credentialFile := filepath.Join(t.TempDir(), "new.token")
	if os.WriteFile(credentialFile, []byte(rawToken+"\n"), 0600) != nil {
		t.Fatal("private token fixture")
	}
	var grant client.ProjectCredentialReceipt
	if json.Unmarshal([]byte(invoke("credentials", "grant", "--credential-file", credentialFile, "--permission", "read", "--key", "grant-reader")), &grant) != nil || grant.ID == "" {
		t.Fatal(grant)
	}
	unnamed := file("unnamed.json", client.UpdateProjectCredentialRequest{ExpectedPermissions: []string{"read"}, Permissions: []string{"read", "write"}})
	if code, out, stderr := mutationInvoke(t, profiles, "owner", "credentials", "update", grant.ID, "--file", unnamed, "--key", "unnamed-update"); code == 0 || out != "" || !strings.Contains(stderr, "must say which worker it acts as") {
		t.Fatalf("write without a worker: %d, %s, %s", code, out, stderr)
	}
	updateFile := file("permissions.json", client.UpdateProjectCredentialRequest{ExpectedPermissions: []string{"read"}, Permissions: []string{"read", "write"}, AnyWorker: true})
	invoke("credentials", "update", grant.ID, "--file", updateFile, "--key", "update-reader")
	staleCode, staleOut, staleErr := mutationInvoke(t, profiles, "owner", "credentials", "update", grant.ID, "--file", updateFile, "--key", "stale-update")
	if staleCode != cli.ExitConflict || staleOut != "" || !strings.Contains(staleErr, "returned current_permissions") {
		t.Fatal(staleCode, staleOut, staleErr)
	}
	invoke("credentials", "revoke", grant.ID, "--key", "revoke-reader")
	invoke("workers", "pause", "--worker", created.ID, "--reason", "Human pause", "--expect-revision", "0", "--key", "pause-inspector")
	var selected client.WorkerPause
	if json.Unmarshal([]byte(invoke("workers", "pause-state", "--worker", created.ID)), &selected) != nil || !selected.Paused || selected.WorkerID != created.ID {
		t.Fatal(selected)
	}
	var own client.WorkerPause
	if json.Unmarshal([]byte(invoke("workers", "pause-state")), &own) != nil || own.Paused || own.WorkerID != worker {
		t.Fatal(own)
	}
	var history client.Page[client.WorkerPauseHistoryEntry]
	if json.Unmarshal([]byte(invoke("workers", "pause-history", "--worker", created.ID)), &history) != nil || len(history.Items) != 1 || history.Items[0].ActorWorkerID != worker {
		t.Fatal(history)
	}
	job := f.call(t, "POST", "/api/v1/projects/"+project+"/jobs", f.admin, worker, map[string]any{"title": "Inspector work", "brief": "Bound target", "worker_id": created.ID})["id"].(string)
	invoke("jobs", "primary-set", job, "--worker", created.ID, "--expect-revision", "0", "--key", "focus-inspector")
	var focus client.PrimaryJob
	if json.Unmarshal([]byte(invoke("jobs", "primary", "--worker", created.ID)), &focus) != nil || focus.JobID != job {
		t.Fatal(focus)
	}
	message := f.call(t, "POST", "/api/v1/projects/"+project+"/messages", f.admin, worker, map[string]any{"recipient_worker_id": created.ID, "body": "Selected inbox"})["id"].(string)
	f.call(t, "POST", "/api/v1/projects/"+project+"/messages", f.admin, created.ID, map[string]any{"recipient_worker_id": worker, "body": "Selected outbox"})
	var inbox client.Page[client.InboxItem]
	if json.Unmarshal([]byte(invoke("inbox", "list", "--worker", created.ID)), &inbox) != nil || len(inbox.Items) != 1 || inbox.Items[0].RecipientWorkerID != created.ID {
		t.Fatal(inbox)
	}
	var outbox client.Page[client.InboxItem]
	if json.Unmarshal([]byte(invoke("inbox", "sent", "--worker", created.ID)), &outbox) != nil || len(outbox.Items) != 1 || outbox.Items[0].SenderWorkerID != created.ID {
		t.Fatal(outbox)
	}
	denied, _, deniedErr := mutationInvoke(t, profiles, "owner", "inbox", "ack", message, "--key", "no-impersonation")
	if denied == 0 || !strings.Contains(deniedErr, "forbidden") {
		t.Fatal(denied, deniedErr)
	}
	if leaked {
		t.Fatal("credential reached query output")
	}
}
func TestProjectOwnerCLIHelpAndMalformedBeforeProfiles(t *testing.T) {
	for _, op := range [][]string{{"reviews", "policy"}, {"reviews", "execution-configure"}, {"reviews", "attempt-settle"}, {"workers", "create"}, {"credentials", "grant"}, {"credentials", "revoke"}, {"credentials", "update"}} {
		code, out, stderr := run(append(op, "--help"), nil)
		if code != 0 || stderr != "" || !strings.Contains(out, "documentation") {
			t.Fatal(op, code, out, stderr)
		}
		if op[0] == "credentials" && op[1] == "grant" && (!strings.Contains(out, "32-256 printable nonspace ASCII bytes") || !strings.Contains(out, "surrounding whitespace is trimmed")) {
			t.Fatal("credential-file bounds missing from local help", out)
		}
	}
	p := filepath.Join(t.TempDir(), "incomplete.json")
	if os.WriteFile(p, []byte(`{"expected_revision":1,"capability_id":"fixture","mode":"independent","queue":[],"channels":["cli"]}`), 0600) != nil {
		t.Fatal("private fixture")
	}
	code, out, stderr := run([]string{"--profiles-file", "/missing/private-profiles", "reviews", "execution-configure", "--file", p, "--key", "bad"}, nil)
	if code == cli.ExitSuccess || out != "" || !strings.Contains(stderr, "invalid_management_input") {
		t.Fatal(code, out, stderr)
	}
	for _, args := range [][]string{{"workers", "create", "--worker-type", "permanent", "--name", " padded ", "--key", "x"}, {"credentials", "grant", "--token-sha256", "raw secret", "--permission", "read", "--key", "x"}, {"credentials", "update", "bad/id", "--file", p, "--key", "x"}} {
		code, out, stderr := run(append([]string{"--profiles-file", "/missing"}, args...), nil)
		if code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "invalid_arguments") {
			t.Fatal(args, code, out, stderr)
		}
	}
}

func TestProjectOwnerSettlementHelpAndExplicitBoolean(t *testing.T) {
	code, out, stderr := run([]string{"reviews", "attempt-settle", "--help"}, nil)
	if code != 0 || stderr != "" {
		t.Fatal(code, stderr)
	}
	var help struct {
		FileExample map[string]any `json:"file_example"`
		Semantics   []string       `json:"semantics"`
	}
	if json.Unmarshal([]byte(out), &help) != nil || help.FileExample["external_action_stopped"] != false {
		t.Fatal("help does not show honest abandonment")
	}
	guidance := strings.Join(help.Semantics, " ")
	if !strings.Contains(guidance, "false") || !strings.Contains(guidance, "true") || !strings.Contains(guidance, "does not stop") {
		t.Fatal("help omits assertion distinction")
	}
	base := map[string]any{"expected_revision": 3, "expected_repository_id": 801, "expected_head_sha": strings.Repeat("b", 40), "expected_external_id": "123456789", "reason": "Explicitly abandon original request", "evidence_reference": "operator-decision"}
	file := filepath.Join(t.TempDir(), "settlement.json")
	for _, value := range []any{true, false, nil, "false"} {
		base["external_action_stopped"] = value
		data, _ := json.Marshal(base)
		if os.WriteFile(file, data, 0600) != nil {
			t.Fatal("fixture write")
		}
		code, out, stderr := run([]string{"--profiles-file", "/missing-settlement-profile", "reviews", "attempt-settle", "review_attempt_" + strings.Repeat("a", 32), "--file", file, "--key", "settle"}, nil)
		valid := value == true || value == false
		invalid := strings.Contains(stderr, "invalid_management_input")
		if code == 0 || out != "" || invalid == valid {
			t.Fatal("explicit boolean admission changed", value, code, stderr)
		}
	}
	delete(base, "external_action_stopped")
	data, _ := json.Marshal(base)
	if os.WriteFile(file, data, 0600) != nil {
		t.Fatal("fixture write")
	}
	_, _, stderr = run([]string{"--profiles-file", "/missing-settlement-profile", "reviews", "attempt-settle", "review_attempt_" + strings.Repeat("a", 32), "--file", file, "--key", "settle"}, nil)
	if !strings.Contains(stderr, "invalid_management_input") {
		t.Fatal("missing boolean accepted")
	}
}

func TestProjectOwnerCLICredentialFileBoundsPreserveHashAndReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, token, padding string
	}{
		{"minimum", strings.Repeat("!", 32), " \t\r\n"},
		{"maximum", strings.Repeat("~", 256), "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setupServiceFixture(t)
			project := f.project(t, "credential-boundary")
			worker := f.worker(t, project, "Owner")
			var leaked atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/credentials") {
					var grant map[string]json.RawMessage
					var digest string
					var permissions []string
					sum := sha256.Sum256([]byte(tc.token))
					if r.URL.RawQuery != "" || json.Unmarshal(body, &grant) != nil || len(grant) != 2 || json.Unmarshal(grant["token_sha256"], &digest) != nil || digest != hex.EncodeToString(sum[:]) || json.Unmarshal(grant["permissions"], &permissions) != nil || !slices.Equal(permissions, []string{"read"}) {
						t.Error("grant must contain only exact digest and permissions without query")
					}
				}
				if bytes.Contains(body, []byte(tc.token)) || strings.Contains(r.URL.RawQuery, tc.token) {
					leaked.Store(true)
				}
				f.handler.ServeHTTP(w, r)
			}))
			defer server.Close()
			profiles := mutationProfiles(t, f, server.URL, map[string][2]string{"owner": {project, worker}})
			credentialFile := filepath.Join(t.TempDir(), "boundary.token")
			if err := os.WriteFile(credentialFile, []byte(tc.padding+tc.token+tc.padding), 0600); err != nil {
				t.Fatal(err)
			}
			code, out, stderr := mutationInvoke(t, profiles, "owner", "credentials", "grant", "--credential-file", credentialFile, "--permission", "read", "--key", "boundary-grant")
			if code != cli.ExitSuccess || stderr != "" || strings.Contains(out, tc.token) || strings.Contains(out, credentialFile) {
				t.Fatal(code, out, stderr)
			}
			var grant client.ProjectCredentialReceipt
			if json.Unmarshal([]byte(out), &grant) != nil || grant.ID == "" || grant.PrincipalID == "" || grant.ProjectID != project || grant.Outcome != "granted" {
				t.Fatal("invalid boundary grant receipt", out)
			}
			// Digest input must preserve the exact receipt and principal from the trimmed file input.
			sum := sha256.Sum256([]byte(tc.token))
			code, replay, stderr := mutationInvoke(t, profiles, "owner", "credentials", "grant", "--token-sha256", hex.EncodeToString(sum[:]), "--permission", "read", "--key", "boundary-grant")
			if code != cli.ExitSuccess || stderr != "" || replay != out || leaked.Load() {
				t.Fatal("credential digest or replay changed", code, replay, stderr)
			}
			if got := f.call(t, "GET", "/api/v1/projects/"+project, tc.token, worker, nil); got["id"] != project {
				t.Fatal("granted boundary token cannot authenticate", got)
			}
		})
	}
}

func TestProjectOwnerCLICredentialFileRejectsInvalidTokensBeforeHTTP(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "invalid-credentials")
	worker := f.worker(t, project, "Owner")
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		f.handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	profiles := mutationProfiles(t, f, server.URL, map[string][2]string{"owner": {project, worker}})
	for _, tc := range []struct {
		name, token string
	}{
		{"empty", ""},
		{"one-byte", "!"},
		{"short", strings.Repeat("!", 31)},
		{"short-padded", " \t" + strings.Repeat("!", 31) + "\r\n"},
		{"long", strings.Repeat("!", 257)},
		{"long-padded", "\t" + strings.Repeat("!", 257) + "\n"},
		{"raw-limit", strings.Repeat("!", 4096)},
		{"past-raw-limit", strings.Repeat("!", 4097)},
		{"excessive-padding", strings.Repeat(" ", 4096) + strings.Repeat("!", 32)},
		{"whitespace-only", " \t\r\n"},
		{"interior-space", strings.Repeat("!", 16) + " " + strings.Repeat("!", 16)},
		{"interior-newline", strings.Repeat("!", 16) + "\n" + strings.Repeat("!", 16)},
		{"control", strings.Repeat("!", 32) + "\x7f"},
		{"non-ascii", strings.Repeat("!", 32) + "é"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentialFile := filepath.Join(t.TempDir(), "rejected.token")
			if err := os.WriteFile(credentialFile, []byte(tc.token), 0600); err != nil {
				t.Fatal(err)
			}
			for _, profileFile := range []string{profiles, filepath.Join(t.TempDir(), "missing-profiles.json")} {
				code, out, stderr := mutationInvoke(t, profileFile, "owner", "credentials", "grant", "--credential-file", credentialFile, "--permission", "read", "--key", "invalid-grant")
				if code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "invalid_management_input") || !strings.Contains(stderr, "no service request was sent") || requests.Load() != 0 {
					t.Fatal("invalid token reached profiles or HTTP", code, out, stderr, requests.Load())
				}
				if strings.Contains(stderr, credentialFile) || tc.token != "" && strings.TrimSpace(tc.token) != "" && strings.Contains(stderr, tc.token) {
					t.Fatal("private credential input reached diagnostics")
				}
			}
		})
	}
}

func TestHostedRecoverCLIUsesExactOriginalRequest(t *testing.T) {
	f, project, worker := reviewExecutionFixture(t, true)
	attempt := "review_attempt_" + strings.Repeat("a", 32)
	operation := "review_operation_" + strings.Repeat("b", 32)
	evidence := "review_evidence_" + strings.Repeat("c", 32)
	input := client.RecoverHostedReviewRequest{
		ExpectedRevision: 6,
		OperationID:      operation,
		CapabilityID:     "fixture",
		RepositoryID:     42,
		HeadSHA:          strings.Repeat("d", 40),
		ExternalID:       "123456",
		CaptureSHA256:    strings.Repeat("e", 64),
	}
	file := filepath.Join(t.TempDir(), "recovery.json")
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, body, 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/"+project+"/reviews/attempts/"+attempt+"/retained-recovery" {
			f.handler.ServeHTTP(w, r)
			return
		}
		calls.Add(1)
		var sent client.RecoverHostedReviewRequest
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil || sent != input || r.Header.Get("Idempotency-Key") != "original-recovery" || r.Header.Get("X-FC-Worker") != worker {
			t.Errorf("wrong recovery request: %+v, %v", sent, err)
			http.Error(w, "wrong recovery request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.HostedReviewRecoveryReceipt{AttemptID: attempt, OperationID: operation, EvidenceID: evidence, Revision: 7, State: "completed"})
	}))
	defer server.Close()
	profiles := mutationProfiles(t, f, server.URL, map[string][2]string{"owner": {project, worker}})
	code, out, stderr := mutationInvoke(t, profiles, "owner", "reviews", "hosted-recover", attempt, "--file", file, "--key", "original-recovery")
	var receipt client.HostedReviewRecoveryReceipt
	if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &receipt) != nil || receipt.EvidenceID != evidence || calls.Load() != 1 {
		t.Fatal(code, out, stderr, calls.Load())
	}
}

func TestProjectOwnerReceiptOutputFailurePreservesRequestValues(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "receipt-recovery")
	worker := f.worker(t, project, "Owner")
	server := httptest.NewServer(f.handler)
	defer server.Close()
	profiles := mutationProfiles(t, f, server.URL, map[string][2]string{"owner": {project, worker}})
	tokenFile := filepath.Join(t.TempDir(), "original.token")
	if err := os.WriteFile(tokenFile, []byte(strings.Repeat("x", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--profiles-file", profiles, "--profile", "owner", "credentials", "grant", "--credential-file", tokenFile, "--permission", "read", "--key", "original-grant"}
	var diagnostic bytes.Buffer
	code := cli.RunContext(t.Context(), args, nil, failedMutationOutput{}, &diagnostic)
	if code != cli.ExitConfig || !strings.Contains(diagnostic.String(), "output_failed") || !strings.Contains(diagnostic.String(), "original request values") || !strings.Contains(diagnostic.String(), "original file contents") || !strings.Contains(diagnostic.String(), "--token-sha256") {
		t.Fatal(code, diagnostic.String())
	}
	sum := sha256.Sum256([]byte(strings.Repeat("x", 32)))
	code, out, stderr := mutationInvoke(t, profiles, "owner", "credentials", "grant", "--token-sha256", hex.EncodeToString(sum[:]), "--permission", "read", "--key", "original-grant")
	if code != cli.ExitSuccess || out == "" || stderr != "" {
		t.Fatal(code, out, stderr)
	}
}

func TestProjectOwnerCLIRepositorySetBound(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "repo-follow")
	worker := f.worker(t, project, "Owner")
	handler := server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	service := httptest.NewServer(handler)
	defer service.Close()
	profiles := mutationProfiles(t, f, service.URL, map[string][2]string{"owner": {project, worker}})
	args := []string{"projects", "repository-set", "--repository", "neworg/repo", "--key", "rename"}
	code, out, stderr := mutationInvoke(t, profiles, "owner", args...)
	var receipt client.ProjectRepositoryReceipt
	if code != 0 || stderr != "" || json.Unmarshal([]byte(out), &receipt) != nil || receipt.ID != project || receipt.Repository != "neworg/repo" || receipt.Outcome != "updated" {
		t.Fatal(code, out, stderr)
	}
	code, again, stderr := mutationInvoke(t, profiles, "owner", args...)
	if code != 0 || again != out || stderr != "" {
		t.Fatal(code, again, stderr)
	}
	for _, bad := range [][]string{{"projects", "repository-set", "--repository", "owner/..", "--key", "bad"}, {"projects", "repository-set", "--repository", "owner/repo", "--project", "../foreign", "--key", "bad"}, {"projects", "repository-set", "--repository", "owner/repo"}} {
		code, out, _ := mutationInvoke(t, profiles, "owner", bad...)
		if code != cli.ExitUsage || out != "" {
			t.Fatal(bad, code, out)
		}
	}
}
