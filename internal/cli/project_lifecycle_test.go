package cli_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestProjectLifecycleCLIBoundCredentialsPaginationAndReplay(t *testing.T) {
	f := setupServiceFixture(t)
	if err := f.store.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	project := f.project(t, "lifecycle-alpha")
	other := f.project(t, "lifecycle-beta")
	worker := f.worker(t, project, "Manager")
	otherWorker := f.worker(t, other, "Other")
	const managerToken = "synthetic-lifecycle-manager-token"
	const secondToken = "synthetic-lifecycle-second-manager-token"
	path := "/api/v1/projects/" + project
	grant := func(token string) string {
		sum := sha256.Sum256([]byte(token))
		result := f.call(t, http.MethodPost, path+"/credentials", f.admin, "", map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "permissions": []string{"manage"}})
		return result["id"].(string)
	}
	managerID, secondID := grant(managerToken), grant(secondToken)
	// The two actual manager grants plus 199 synthetic list rows.
	if _, err := f.store.DB().ExecContext(t.Context(), `
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<199)
		INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked)
		SELECT printf('credential_lifecycle_%03d',i),printf('principal_lifecycle_%03d',i),printf('%064x',i),0,0 FROM n;
		INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage)
		SELECT id,?,1,0,0 FROM credentials WHERE id GLOB 'credential_lifecycle_*'`, project); err != nil {
		t.Fatal(err)
	}
	member := "credential_lifecycle_001"
	labelPath := path + "/credentials/" + member + "/label"
	var mu sync.Mutex
	lost := map[string]int{}
	dropKeys := map[string]string{path: "delete-once", labelPath: "label-once", path + "/archive": "archive-once", path + "/restore": "restore-once"}
	firstReceipts := map[string]string{}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := lost[r.URL.Path]
		expectedKey, expected := dropKeys[r.URL.Path]
		expected = expected && r.Header.Get("Idempotency-Key") == expectedKey && (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete)
		drop := expected && n == 0
		if expected {
			lost[r.URL.Path] = n + 1
		}
		mu.Unlock()
		if drop {
			recorder := httptest.NewRecorder()
			f.handler.ServeHTTP(recorder, r)
			if recorder.Code != 200 {
				t.Errorf("mutation did not commit %s: %d %s", r.URL.Path, recorder.Code, recorder.Body.String())
			}
			mu.Lock()
			firstReceipts[r.URL.Path] = recorder.Body.String()
			mu.Unlock()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	dir := t.TempDir()
	entries := map[string]any{}
	for _, entry := range []struct{ name, token, project, worker string }{
		{"admin", f.admin, project, worker},
		{"manager", managerToken, project, worker},
		{"second", secondToken, project, worker},
		{"other", f.admin, other, otherWorker},
	} {
		credentialFile := writeCredential(t, dir, entry.name, entry.token)
		entries[entry.name] = map[string]any{"server_url": service.URL, "instance_id": f.store.InstanceID(), "project_id": entry.project, "worker_id": entry.worker, "credential_file": credentialFile}
	}
	profiles := filepath.Join(dir, "profiles.json")
	if err := os.WriteFile(profiles, encode(t, map[string]any{"version": 1, "profiles": entries}), 0600); err != nil {
		t.Fatal(err)
	}
	ok := func(profile string, args ...string) string {
		t.Helper()
		code, out, stderr := mutationInvoke(t, profiles, profile, args...)
		if code != cli.ExitSuccess || stderr != "" || strings.Contains(out, managerToken) || strings.Contains(out, secondToken) {
			t.Fatalf("command failed %v: %d %s %s", args, code, out, stderr)
		}
		return out
	}
	denied := func(profile string, args ...string) {
		t.Helper()
		code, out, stderr := mutationInvoke(t, profiles, profile, args...)
		if code == cli.ExitSuccess || out != "" || stderr == "" {
			t.Fatalf("unexpected success %v: %d %s %s", args, code, out, stderr)
		}
	}
	var first client.ProjectCredentialList
	if err := json.Unmarshal([]byte(ok("manager", "credentials", "list")), &first); err != nil || len(first.Items) != 32 || first.Cursor == "" {
		t.Fatalf("first page %d %v", len(first.Items), err)
	}
	seen := map[string]bool{}
	var finalCursor string
	for page := first; ; {
		for _, row := range page.Items {
			if seen[row.ID] {
				t.Fatal("duplicate credential", row.ID)
			}
			seen[row.ID] = true
		}
		if page.Cursor == "" {
			if len(page.Items) != 9 {
				t.Fatalf("final page has %d items", len(page.Items))
			}
			break
		}
		if len(page.Items) != 32 || len(seen) >= 201 {
			t.Fatal("invalid continuation", len(seen))
		}
		finalCursor = page.Cursor
		var rest client.ProjectCredentialList
		if err := json.Unmarshal([]byte(ok("manager", "credentials", "list", "--cursor", page.Cursor)), &rest); err != nil {
			t.Fatal(err)
		}
		page = rest
	}
	denied("manager", "credentials", "list", "--credential-id", member)
	denied("manager", "credentials", "list", "--credential-id", member, "--cursor", first.Cursor)
	if len(seen) != 201 || !seen[managerID] || !seen[secondID] || !seen[member] {
		t.Fatal("missing credentials", len(seen))
	}
	denied("second", "credentials", "list", "--cursor", first.Cursor)
	denied("other", "credentials", "list", "--cursor", first.Cursor)
	denied("admin", "credentials", "list", "--cursor", first.Cursor)
	// Isolate project scope from credential scope: the same administrator
	// cannot carry a bound project's cursor into another bound project.
	var adminPage client.ProjectCredentialList
	if err := json.Unmarshal([]byte(ok("admin", "credentials", "list")), &adminPage); err != nil || adminPage.Cursor == "" {
		t.Fatal("administrator page", err)
	}
	denied("other", "credentials", "list", "--cursor", adminPage.Cursor)
	// Grant an existing login in the selected project and replay the same receipt.
	add := []string{"credentials", "add", member, "--permission", "read", "--key", "join-other"}
	denied("other", append(add, "--project", project)...)
	denied("other", append(add, "--worker", otherWorker)...)
	var joined client.AddProjectCredentialReceipt
	receipt := ok("other", add...)
	if err := json.Unmarshal([]byte(receipt), &joined); err != nil || joined.ID != member || joined.ProjectID != other || joined.Outcome != "added" || strings.Join(joined.Permissions, ",") != "read" || ok("other", add...) != receipt {
		t.Fatalf("wrong or unrecoverable project grant: %+v %v", joined, err)
	}
	var projects client.ProjectList
	if err := json.Unmarshal([]byte(ok("admin", "projects", "list", "--limit", "1")), &projects); err != nil || len(projects.Items) != 1 || !projects.HasMore || projects.Cursor == "" {
		t.Fatal("project continuation was unavailable", projects, err)
	}
	denied("admin", "projects", "list", "--archived", "--cursor", projects.Cursor)
	var nextProject client.ProjectList
	if err := json.Unmarshal([]byte(ok("admin", "projects", "list", "--limit", "1", "--cursor", projects.Cursor)), &nextProject); err != nil || len(nextProject.Items) != 1 || nextProject.HasMore || nextProject.Items[0].ID == projects.Items[0].ID {
		t.Fatal("project continuation changed or duplicated identity", nextProject, err)
	}
	var secondPage client.ProjectCredentialList
	if err := json.Unmarshal([]byte(ok("second", "credentials", "list")), &secondPage); err != nil || secondPage.Cursor == "" {
		t.Fatal("second page", err)
	}
	// A previously signed cursor and an exact committed receipt are
	// insufficient once management is lost.
	secondLabel := []string{"credentials", "label", "credential_lifecycle_002", "--label", "Second manager", "--key", "second-label"}
	_ = ok("second", secondLabel...)
	f.call(t, http.MethodPut, path+"/credentials/"+secondID, f.admin, "", map[string]any{"expected_permissions": []string{"manage"}, "permissions": []string{"read", "write"}})
	denied("second", "credentials", "list", "--cursor", secondPage.Cursor)
	denied("second", secondLabel...)
	denied("second", "credentials", "label", member, "--label", "Denied", "--key", "denied-label")
	var visible client.ProjectList
	if err := json.Unmarshal([]byte(ok("manager", "projects", "list")), &visible); err != nil || len(visible.Items) != 1 || visible.Items[0].ID != project {
		t.Fatal("manager must see only the granted project", visible, err)
	}

	recoverMutation := func(endpoint string, args ...string) string {
		t.Helper()
		code, out, stderr := mutationInvoke(t, profiles, "manager", args...)
		if code != cli.ExitService || out != "" || !strings.Contains(stderr, `"outcome_unknown":true`) {
			t.Fatalf("lost response was not uncertain %v: %d %s %s", args, code, out, stderr)
		}
		mu.Lock()
		calls := lost[endpoint]
		receipt := firstReceipts[endpoint]
		mu.Unlock()
		if calls != 1 {
			t.Fatal("automatic retry", endpoint, calls)
		}
		replayed := ok("manager", args...)
		if !bytes.Equal(bytes.TrimSpace([]byte(receipt)), bytes.TrimSpace([]byte(replayed))) {
			// Native client emits typed deterministic receipts, while server
			// map encoding can order fields differently. Compare exact values.
			var want, got map[string]any
			if json.Unmarshal([]byte(receipt), &want) != nil || json.Unmarshal([]byte(replayed), &got) != nil || len(want) != len(got) {
				t.Fatal("different recovered receipt", receipt, replayed)
			}
			for key, value := range want {
				if got[key] != value {
					t.Fatal("changed receipt value", key, value, got[key])
				}
			}
		}
		return replayed
	}
	var label client.CredentialLabelReceipt
	if err := json.Unmarshal([]byte(recoverMutation(labelPath, "credentials", "label", member, "--label", "On call", "--key", "label-once")), &label); err != nil || label.ID != member || label.Label != "On call" || label.Outcome != "labeled" {
		t.Fatal(label, err)
	}
	var archive client.ProjectArchiveReceipt
	if err := json.Unmarshal([]byte(recoverMutation(path+"/archive", "projects", "archive", "--key", "archive-once")), &archive); err != nil || archive.ID != project || !archive.Archived {
		t.Fatal(archive, err)
	}
	projects = client.ProjectList{}
	if err := json.Unmarshal([]byte(ok("admin", "projects", "list", "--limit", "100")), &projects); err != nil || len(projects.Items) != 1 || projects.Items[0].ID != other {
		t.Fatal("archived project appeared in active list", projects, err)
	}
	if err := json.Unmarshal([]byte(ok("admin", "projects", "list", "--archived")), &projects); err != nil || len(projects.Items) != 2 {
		t.Fatal("archived list", projects, err)
	}
	var rest client.ProjectCredentialList
	if err := json.Unmarshal([]byte(ok("manager", "credentials", "list", "--cursor", finalCursor)), &rest); err != nil || len(rest.Items) != 9 || rest.Cursor != "" {
		t.Fatal("retained archived page lost", rest, err)
	}
	denied("manager", "credentials", "label", member, "--clear", "--key", "blocked-archive-label")
	if err := json.Unmarshal([]byte(recoverMutation(path+"/restore", "projects", "restore", "--key", "restore-once")), &archive); err != nil || archive.ID != project || archive.Archived {
		t.Fatal(archive, err)
	}
	label = client.CredentialLabelReceipt{}
	if err := json.Unmarshal([]byte(ok("manager", "credentials", "label", member, "--clear", "--key", "clear-once")), &label); err != nil || label.Label != "" || label.Outcome != "cleared" {
		t.Fatal(label, err)
	}
	if err := json.Unmarshal([]byte(ok("manager", "credentials", "label", member, "--clear", "--key", "clear-fresh")), &label); err != nil || label.Outcome != "unchanged" {
		t.Fatal(label, err)
	}
	create := []string{"projects", "create", "--name", "Third", "--repository", "example/third", "--worker", "First", "--watch-branch", "main", "--watch-branch", "develop", "--key", "third-project"}
	denied("manager", append(create, "--worker", "Duplicate")...)
	var created client.ProjectCreateReceipt
	result := ok("manager", create...)
	if err := json.Unmarshal([]byte(result), &created); err != nil || created.ManagerCredentialID != managerID || created.WorkerID == "" || created.ID == "" || ok("manager", create...) != result {
		t.Fatalf("project and worker receipt: %+v %v", created, err)
	}
	var labelEvents, archiveEvents, restoreEvents int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM events WHERE project_id=? AND event_type='credentials.labeled'),
		(SELECT count(*) FROM events WHERE project_id=? AND event_type='projects.archived'),
		(SELECT count(*) FROM events WHERE project_id=? AND event_type='projects.restored')`, project, project, project).Scan(&labelEvents, &archiveEvents, &restoreEvents); err != nil || labelEvents != 3 || archiveEvents != 1 || restoreEvents != 1 {
		t.Fatalf("mutation replay duplicated events %d %d %d %v", labelEvents, archiveEvents, restoreEvents, err)
	}
	var handle string
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT handle FROM project_handles WHERE project_id=?", project).Scan(&handle); err != nil {
		t.Fatal(err)
	}
	var deleted client.ProjectDeleteReceipt
	if err := json.Unmarshal([]byte(recoverMutation(path, "projects", "delete", "--confirm", handle, "--key", "delete-once")), &deleted); err != nil || deleted.ID != project || deleted.Outcome != "deleted" || deleted.Snapshot == "" {
		t.Fatal(deleted, err)
	}
}

func TestProjectLifecycleCLIRejectsUnboundOverridesAndMalformedArguments(t *testing.T) {
	for _, args := range [][]string{
		{"projects", "list", "--project", "foreign"}, {"projects", "list", "--limit", "0"}, {"projects", "list", "--limit", "101"},
		{"projects", "list", "--archived=true"}, {"projects", "list", "--cursor", ""}, {"credentials", "list", "--limit", "10"},
		{"credentials", "list", "--cursor", "a", "--cursor", "b"}, {"credentials", "label", "credential-a", "--key", "label-key"},
		{"credentials", "label", "credential-a", "--label", "", "--key", "label-key"}, {"credentials", "label", "credential-a", "--label", "name", "--clear", "--key", "label-key"},
		{"credentials", "label", "credential-a", "--clear", "--key", "label-key", "--project", "foreign"},
		{"projects", "archive", "--key", "archive-key", "--project", "foreign"}, {"projects", "restore"}, {"projects", "delete", "--key", "delete-key"},
	} {
		code, out, stderr := run(append([]string{"--profiles-file", "/missing-private-profile"}, args...), nil)
		if code != cli.ExitUsage || out != "" || !strings.Contains(stderr, "invalid_arguments") {
			t.Fatalf("invalid command reached profile or service %v: %d %s %s", args, code, out, stderr)
		}
	}
}
