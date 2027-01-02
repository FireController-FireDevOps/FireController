package mcpadapter_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRemoteMultiProjectConnectorSDKScopesDiscoveryAndReplay(t *testing.T) {
	f, service, waitReady, waitDone, _ := connectorFixture(t)
	second := connectorNative(t, f, "POST", "/api/v1/projects", f.admin, "", "multi-second-project",
		map[string]string{"name": "Second project", "repository": "example/second", "handle": "second-project"}, 200)["id"].(string)
	secondWorker := connectorNative(t, f, "POST", "/api/v1/projects/"+second+"/workers", f.admin, "", "multi-second-worker",
		map[string]string{"worker_type": "permanent", "name": "Second worker"}, 200)["id"].(string)
	third := connectorNative(t, f, "POST", "/api/v1/projects", f.admin, "", "multi-third-project",
		map[string]string{"name": "Third project", "repository": "example/third"}, 200)["id"].(string)
	bearer := core.NewID("synthetic")
	hash := sha256.Sum256([]byte(bearer))
	projects := []map[string]any{
		{"project_id": f.project, "worker_id": f.sender, "permissions": []string{"read", "write"}},
		{"project_id": second, "worker_id": secondWorker, "permissions": []string{"read", "write"}},
	}
	receipt := connectorNative(t, f, "POST", "/api/v1/operator/connector-credentials", f.admin, "", "multi-grant",
		map[string]any{"token_sha256": hex.EncodeToString(hash[:]), "projects": projects}, 200)

	singleBearer := core.NewID("synthetic")
	connectorGrant(t, f, singleBearer, f.sender, "legacy-connector", []string{"read"}, 200)
	single := connectorSDK(t, service, singleBearer, "2025-11-25")
	multi := connectorSDK(t, service, bearer, "2025-11-25")
	legacyCatalog := remoteToolCatalog(t, single)
	multiCatalog := remoteToolCatalog(t, multi)
	// Both remote catalogs carry connector_projects (for as_worker).
	if len(multiCatalog) != len(legacyCatalog) {
		t.Fatalf("scope-aware catalog size %d, legacy %d", len(multiCatalog), len(legacyCatalog))
	}
	legacyTools := make(map[string]*mcp.Tool, len(legacyCatalog))
	for _, tool := range legacyCatalog {
		legacyTools[tool.Name] = tool
	}
	for _, tool := range multiCatalog {
		legacy := legacyTools[tool.Name]
		if tool.Name == "connector_projects" {
			if legacy == nil || tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
				t.Fatal("project discovery should be read-only on every remote catalog")
			}
			continue
		}
		if legacy == nil || !reflect.DeepEqual(tool.Annotations, legacy.Annotations) {
			t.Fatalf("missing legacy tool or changed annotations for %s", tool.Name)
		}
		if tool.Name == "batch" {
			continue // its calls carry their own project selectors
		}
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("%s has no object schema", tool.Name)
		}
		properties := schema["properties"].(map[string]any)
		selector, ok := properties["project"].(map[string]any)
		if !ok || selector["type"] != "string" || selector["default"] != nil {
			t.Fatalf("%s has an invalid project selector", tool.Name)
		}
		required := schema["required"].([]any)
		if !containsProjectSelector(required) || schema["additionalProperties"] != false {
			t.Fatalf("%s schema does not require project or allowlist properties", tool.Name)
		}
	}
	list := call(t, multi, "connector_projects", map[string]any{})
	if list.IsError {
		t.Fatal("granted project discovery failed")
	}
	encoded, err := json.Marshal(list.StructuredContent)
	if err != nil || !strings.Contains(string(encoded), f.project) || !strings.Contains(string(encoded), second) ||
		!strings.Contains(string(encoded), "second-project") || strings.Contains(string(encoded), third) {
		t.Fatal("discovery did not return exactly the allowed project identities", err)
	}

	foreignProject, err := multi.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "context", Arguments: map[string]any{"project": third},
	})
	if err != nil || foreignProject == nil {
		t.Fatalf("well-formed project selection did not return a tool result: %v", err)
	}
	errorResult(t, foreignProject, "invalid_arguments")

	for _, input := range []any{map[string]any{}, map[string]any{"project": nil}} {
		out, err := multi.CallTool(t.Context(), &mcp.CallToolParams{Name: "context", Arguments: input})
		if err == nil && (out == nil || !out.IsError) {
			t.Fatal("accepted missing or malformed project selector")
		}
	}
	targets := []struct{ selector, projectID, workerID string }{
		{f.project, f.project, f.sender},
		{"second-project", second, secondWorker},
	}
	connectorNative(t, f, "POST", "/api/v1/projects/"+f.project+"/messages", f.admin, f.recipient, "scoped-inbox-summary",
		map[string]string{"recipient_worker_id": f.sender, "body": "Pending in the first project"}, 201)
	var inbox client.InboxListPage
	decodeResult(t, call(t, multi, "inbox_list", map[string]any{"project": f.project, "as_worker": f.sender}), &inbox)
	if inbox.Summary != `1 pending, 0 over 1h, oldest 0m from Recipient: "Pending in the first project"` || len(inbox.Items) != 1 {
		t.Fatalf("bound connector inbox lost its summary: %+v", inbox)
	}
	decodeResult(t, call(t, multi, "inbox_list", map[string]any{"project": "second-project", "as_worker": secondWorker}), &inbox)
	if inbox.Summary != "0 pending, 0 over 1h" || len(inbox.Items) != 0 {
		t.Fatalf("connector inbox summary crossed project bindings: %+v", inbox)
	}
	jobArgs := func(project string) map[string]any {
		return map[string]any{"project": project, "title": "Synthetic selected project", "status": "parked", "idempotency_key": "same-key-for-two-projects"}
	}
	var results [2]client.JobReceipt
	for _, target := range targets {
		var identity profile.Context
		decodeResult(t, call(t, multi, "context", map[string]any{"project": target.selector}), &identity)
		if identity.ProjectID != target.projectID || identity.WorkerID != target.workerID {
			t.Fatal("selected project did not use its retained worker")
		}
	}
	type creation struct {
		index int
		out   *mcp.CallToolResult
		err   error
	}
	created := make(chan creation, len(targets))
	for i, target := range targets {
		go func() {
			out, err := multi.CallTool(t.Context(), &mcp.CallToolParams{Name: "jobs_create", Arguments: jobArgs(target.selector)})
			created <- creation{i, out, err}
		}()
	}
	for range targets {
		value := <-created
		if value.err != nil {
			t.Fatal(value.err)
		}
		decodeResult(t, value.out, &results[value.index])
	}
	if results[0].ID == "" || results[1].ID == "" || results[0].ID == results[1].ID {
		t.Fatal("same request key crossed project boundaries")
	}
	for i, target := range targets {
		var replay client.JobReceipt
		decodeResult(t, call(t, multi, "jobs_create", jobArgs(target.selector)), &replay)
		if !reflect.DeepEqual(replay, results[i]) {
			t.Fatal("exact same-project replay changed receipt")
		}
		var count int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM events WHERE event_type='job.created' AND project_id=? AND resource_id=? AND actor_id=?`,
			target.projectID, replay.ID, receipt["principal_id"]).Scan(&count); err != nil || count != 1 {
			t.Fatal("write event was duplicated or attributed to the wrong project or principal", count, err)
		}
	}
	if foreign := call(t, multi, "job_read", map[string]any{"project": f.project, "job_id": results[1].ID}); !foreign.IsError {
		t.Fatal("job read crossed projects")
	}

	var snapshot client.InboxSnapshot
	decodeResult(t, call(t, multi, "inbox_snapshot", map[string]any{"project": f.project}), &snapshot)
	type waitOutcome struct {
		result *mcp.CallToolResult
		err    error
	}
	waiting := make(chan waitOutcome, 1)
	go func() {
		out, err := multi.CallTool(t.Context(), &mcp.CallToolParams{Name: "wait_for_messages", Arguments: map[string]any{
			"project": f.project, "cursor": snapshot.EventCursor, "wait_seconds": 5,
		}})
		waiting <- waitOutcome{out, err}
	}()
	waitConnectorSignal(t, waitReady)
	projectPath := "/api/v1/projects/" + f.project
	grantPath := projectPath + "/credentials/" + receipt["id"].(string)
	connectorNative(t, f, "PUT", grantPath, f.admin, "", "withdraw-selected-write",
		map[string]any{"expected_permissions": []string{"read", "write"}, "permissions": []string{"read"}}, 200)
	connectorNative(t, f, "POST", projectPath+"/messages", f.admin, f.recipient, "deliver-after-selected-downgrade",
		map[string]string{"recipient_worker_id": f.sender, "body": "Synthetic selected-project wait result"}, 201)
	select {
	case value := <-waiting:
		if value.err != nil {
			t.Fatal(value.err)
		}
		errorResult(t, value.result, "connector_access_changed", bearer, "Synthetic selected-project wait result")
	case <-time.After(4 * time.Second):
		t.Fatal("selected-project wait did not settle after downgrade")
	}
	waitConnectorSignal(t, waitDone)
	connectorNative(t, f, "DELETE", grantPath, f.admin, "", "withdraw-one-project", nil, 200)
	if denied := call(t, multi, "context", map[string]any{"project": f.project}); !denied.IsError {
		t.Fatal("withdrawn binding remained usable")
	}
	var remaining profile.Context
	decodeResult(t, call(t, multi, "context", map[string]any{"project": second}), &remaining)
	if remaining.ProjectID != second || remaining.WorkerID != secondWorker {
		t.Fatal("withdrawing one grant changed the other binding")
	}
	// The transport can reject a malformed envelope before MCP dispatch. Use a
	// separate SDK connection because this rejection may close the client session.
	malformed := connectorSDK(t, service, bearer, "2025-11-25")
	duplicate := json.RawMessage(`{"project":"second-project","project":"second-project"}`)
	out, err := malformed.CallTool(t.Context(), &mcp.CallToolParams{Name: "context", Arguments: duplicate})
	if err == nil && (out == nil || !out.IsError) {
		t.Fatal("accepted duplicate project selectors")
	}
}

func containsProjectSelector(values []any) bool {
	for _, value := range values {
		if value == "project" {
			return true
		}
	}
	return false
}

// The two job selections are mutually exclusive, so cover the advertised
// property set across both successful calls through the real loopback daemon.
func TestRemoteWorkerSpawnAdvertisedFields(t *testing.T) {
	f, service, _, _, _ := connectorFixture(t)
	base := "/api/v1/projects/" + f.project
	second := connectorNative(t, f, "POST", "/api/v1/projects", f.admin, "", "spawn-second-project",
		map[string]string{"name": "Other project", "repository": "example/spawn-other", "handle": "spawn-other"}, 200)["id"].(string)
	worker := connectorNative(t, f, "POST", "/api/v1/projects/"+second+"/workers", f.admin, "", "spawn-second-worker",
		map[string]string{"worker_type": "permanent", "name": "Other worker"}, 200)["id"].(string)
	token := core.NewID("synthetic")
	sum := sha256.Sum256([]byte(token))
	connectorNative(t, f, "POST", "/api/v1/operator/connector-credentials", f.admin, "", "spawn-multi-grant",
		map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "projects": []map[string]any{
			{"project_id": f.project, "worker_id": "*", "permissions": []string{"read", "write"}},
			{"project_id": second, "worker_id": worker, "permissions": []string{"read"}},
		}}, 200)
	session := connectorSDK(t, service, token, "2025-11-25")
	var advertised []string
	for _, tool := range remoteToolCatalog(t, session) {
		if tool.Name == "worker_spawn" {
			advertised = slices.Sorted(maps.Keys(tool.InputSchema.(map[string]any)["properties"].(map[string]any)))
			break
		}
	}

	job := connectorNative(t, f, "POST", base+"/jobs", f.admin, f.sender, "prepare-spawn-job",
		map[string]string{"title": "Existing synthetic job", "brief": "Keep these instructions."}, 201)
	existing := map[string]any{
		"project": f.project, "as_worker": f.sender, "idempotency_key": "spawn-existing-job",
		"worker_type": "temporary", "name": "Claude launch", "role_brief": "Follow the assigned job.", "host": "fixture-host", "kind": "claude",
		"job_id": job["id"], "expected_revision": job["revision"],
		"model": "sonnet[1m]", "effort": "high", "permission_mode": "acceptEdits", "extra_instructions": "Use a separate worktree.",
	}
	created := map[string]any{
		"project": f.project, "as_worker": f.sender, "idempotency_key": "spawn-new-job",
		"worker_type": "permanent", "name": "Codex launch", "role_brief": "Work on the new job.", "host": "fixture-host", "kind": "codex",
		"model": "fixture-model", "effort": "not_applicable", "title": "New synthetic job", "brief": "Keep this new brief.", "show_visitors": true,
	}
	covered := maps.Clone(existing)
	maps.Copy(covered, created)
	if fields := slices.Sorted(maps.Keys(covered)); !slices.Equal(fields, advertised) {
		t.Fatalf("worker_spawn fixture fields %v differ from the advertised properties %v", fields, advertised)
	}

	stale := maps.Clone(existing)
	stale["cwd"] = "/synthetic/checkout"
	refusal := call(t, session, "worker_spawn", stale)
	errorResult(t, refusal, "invalid_arguments")
	errorBody := refusal.StructuredContent.(map[string]any)["error"].(map[string]any)
	if details, ok := errorBody["details"].(map[string]any); !ok || details["reason"] != "undeclared_field" || details["field"] != "cwd" ||
		!strings.Contains(errorBody["action"].(string), "Remove cwd") {
		t.Fatalf("stale checkout argument produced an unexpected diagnostic: %v", errorBody)
	}
	for _, args := range []map[string]any{existing, created} {
		for field, want := range map[string]string{"model": workerspawn.ModelRequired, "effort": workerspawn.EffortRequired, "worker_type": "Choose worker_type temporary or permanent."} {
			incomplete := maps.Clone(args)
			delete(incomplete, field)
			refusal := call(t, session, "worker_spawn", incomplete)
			errorResult(t, refusal, "invalid_arguments")
			if refusal.StructuredContent.(map[string]any)["error"].(map[string]any)["message"] != want {
				t.Fatalf("missing-%s refusal does not ask for it", field)
			}
		}
		var receipt workerspawn.Receipt
		decodeResult(t, call(t, session, "worker_spawn", args), &receipt)
		if receipt.State != "pending" || receipt.Kind != args["kind"] || receipt.Host != args["host"] ||
			args["job_id"] != nil && receipt.JobID != args["job_id"] {
			t.Fatalf("unexpected spawn receipt %+v", receipt)
		}
		var role client.RoleBrief
		decodeResult(t, call(t, session, "worker_role_read", map[string]any{
			"project": f.project, "as_worker": f.sender, "worker_id": receipt.WorkerID,
		}), &role)
		if role.Body != args["role_brief"] {
			t.Fatal("worker_spawn did not retain the supplied role")
		}
		var assigned client.Job
		decodeResult(t, call(t, session, "job_read", map[string]any{
			"project": f.project, "as_worker": f.sender, "job_id": receipt.JobID,
		}), &assigned)
		if assigned.WorkerID != receipt.WorkerID || args["job_id"] != nil && assigned.Brief != "Keep these instructions." ||
			args["title"] != nil && (assigned.Title != args["title"] || assigned.Brief != args["brief"]) {
			t.Fatal("worker_spawn did not assign or create the selected job")
		}
		if assigned.ShowVisitors == nil || *assigned.ShowVisitors != (args["show_visitors"] == true) {
			t.Fatal("worker_spawn lost whether visitors see the job")
		}
		claimed := connectorNative(t, f, "POST", base+"/wake/launches/"+receipt.LaunchID+"/claim", f.admin, "", "claim-"+receipt.LaunchID,
			map[string]string{"host": "fixture-host"}, 200)["launch"].(map[string]any)
		if claimed["name"] != args["name"] || claimed["model"] != args["model"] || claimed["effort"] != args["effort"] ||
			claimed["permission_mode"] != args["permission_mode"] ||
			args["extra_instructions"] != nil && !strings.Contains(claimed["message"].(string), args["extra_instructions"].(string)) {
			t.Fatal("worker_spawn lost advertised launch options")
		}
	}
}

func TestRemoteConnectorSDKSelectsEitherBoundWorker(t *testing.T) {
	f, service, _, _, _ := connectorFixture(t)
	bearer := core.NewID("synthetic")
	second := connectorNative(t, f, "POST", "/api/v1/projects", f.admin, "", "two-worker-second-project",
		map[string]string{"name": "Second", "repository": "example/second", "handle": "second-project"}, 200)["id"].(string)
	secondWorker := connectorNative(t, f, "POST", "/api/v1/projects/"+second+"/workers", f.admin, "", "two-worker-second-worker",
		map[string]string{"worker_type": "permanent", "name": "Second worker"}, 200)["id"].(string)
	hash := sha256.Sum256([]byte(bearer))
	grant := connectorNative(t, f, "POST", "/api/v1/operator/connector-credentials", f.admin, "", "two-worker-connector",
		map[string]any{"token_sha256": hex.EncodeToString(hash[:]), "projects": []map[string]any{
			{"project_id": f.project, "worker_id": f.sender, "permissions": []string{"read"}},
			{"project_id": second, "worker_id": secondWorker, "permissions": []string{"read"}},
		}}, 200)
	workers := []string{f.sender, f.recipient}
	connectorNative(t, f, "PUT", "/api/v1/projects/"+f.project+"/credentials/"+grant["id"].(string)+"/workers",
		f.admin, "", "two-worker-roster", map[string][]string{
			"expected_worker_ids": {f.sender},
			"worker_ids":          workers,
		}, 200)
	session := connectorSDK(t, service, bearer, "2025-11-25")
	var catalog struct {
		Projects []struct {
			ProjectID string   `json:"project_id"`
			WorkerIDs []string `json:"worker_ids"`
		} `json:"projects"`
	}
	decodeResult(t, call(t, session, "connector_projects", map[string]any{}), &catalog)
	slices.Sort(workers)
	discovered := map[string][]string{}
	for _, project := range catalog.Projects {
		discovered[project.ProjectID] = project.WorkerIDs
	}
	if len(catalog.Projects) != 2 || !slices.Equal(discovered[f.project], workers) ||
		!slices.Equal(discovered[second], []string{secondWorker}) {
		t.Fatalf("unexpected project/worker discovery: %+v", catalog)
	}
	omitted, err := session.CallTool(t.Context(), &mcp.CallToolParams{
		Name: "context", Arguments: map[string]any{"project": f.project},
	})
	if err != nil || omitted == nil {
		t.Fatalf("omitted worker selector did not return a tool result: %v", err)
	}
	errorResult(t, omitted, "invalid_arguments")
	diagnostic, err := json.Marshal(omitted.StructuredContent)
	if err != nil || !strings.Contains(string(diagnostic), "This connection may act as several workers in this project") {
		t.Fatalf("expected a worker-selection diagnostic, got %s (marshal error: %v)", diagnostic, err)
	}

	var singleton profile.Context
	decodeResult(t, call(t, session, "context", map[string]any{"project": second}), &singleton)
	if singleton.ProjectID != second || singleton.WorkerID != secondWorker {
		t.Fatal("omitted HTTP worker selector did not reach the singleton identity")
	}

	for _, worker := range workers {
		var identity profile.Context
		decodeResult(t, call(t, session, "context", map[string]any{"project": f.project, "as_worker": worker}), &identity)
		if identity.ProjectID != f.project || identity.WorkerID != worker {
			t.Fatal("explicit HTTP worker selector did not reach the selected identity")
		}
	}
}
