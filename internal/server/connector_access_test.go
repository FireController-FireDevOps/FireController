package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

const multiProjectConnectorPath = "/api/v1/operator/connector-credentials"

type testConnectorGrant struct {
	ProjectID   string   `json:"project_id"`
	WorkerID    string   `json:"worker_id,omitempty"`
	Permissions []string `json:"permissions"`
}

func TestProvisionPersonalCredentialKeepsProjectRolesSeparate(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	const outside = "project_fixture_outside"
	if _, err := f.store.DB().Exec(`INSERT INTO projects(id,name,github_repository_id,repository) VALUES(?,'Other project',3,'owner/outside');
INSERT INTO project_handles(project_id,handle) VALUES(?,'outside')`, outside, outside); err != nil {
		t.Fatal(err)
	}
	const endpoint = "/api/v1/operator/browser-credentials"
	const token = "synthetic-personal-shared-project-token"
	oneGrant := testConnectorGrant{ProjectID: one, Permissions: []string{"read", "write"}}
	twoGrant := testConnectorGrant{ProjectID: two, Permissions: []string{"read"}}
	body := connectorGrantBody(t, token, oneGrant, twoGrant)
	manager := "synthetic-personal-issuer-project-manager"
	projectManagerGrant(t, f, one, manager)
	require(t, request(f.handler, "POST", endpoint, manager, "not-instance-admin", "", body), http.StatusForbidden)
	otherWorker := f.worker(t, two, "other worker")
	bad := twoGrant
	bad.WorkerID = otherWorker
	require(t, request(f.handler, "POST", endpoint, f.admin, "no-browser-worker-binding", "", connectorGrantBody(t, token, oneGrant, bad)), http.StatusBadRequest)
	created := require(t, request(f.handler, "POST", endpoint, f.admin, "issue-personal", "", body), http.StatusOK)
	id := created["id"].(string)
	var count int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM connector_credentials WHERE credential_id=?`, id).Scan(&count); err != nil || count != 0 {
		t.Fatal("personal credential acquired a connector worker binding", count, err)
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+one, token, "", "", ""), http.StatusOK)
	require(t, request(f.handler, "GET", "/api/v1/projects/"+two, token, "", "", ""), http.StatusOK)
	require(t, request(f.handler, "GET", "/api/v1/projects/"+outside, token, "", "", ""), http.StatusForbidden)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+one+"/workers", token, "allowed-write", "", `{"name":"synthetic"}`), http.StatusOK)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+two+"/workers", token, "denied-write", "", `{"name":"synthetic"}`), http.StatusForbidden)
}

func connectorGrantBody(t *testing.T, token string, projects ...testConnectorGrant) string {
	t.Helper()
	sum := sha256.Sum256([]byte(token))
	body, err := json.Marshal(map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "projects": projects})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestProvisionMultiProjectConnectorRollsBackEarlierProject(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	if one > two {
		one, two = two, one
	}
	worker := f.worker(t, one, "First")
	// Provisioning sorts by project ID, so the first grant and audit event
	// are written before the unavailable worker in the second project.
	first := testConnectorGrant{one, worker, []string{"read"}}
	second := testConnectorGrant{two, worker, []string{"read"}}
	tables := []string{"credentials", "grants", "connector_credentials", "events"}
	before := make([]int, len(tables))
	for i, table := range tables {
		before[i] = count(t, f.store, table)
	}
	body := connectorGrantBody(t, "synthetic-connector-rollback", first, second)
	require(t, request(f.handler, "POST", multiProjectConnectorPath, f.admin, "wrong-project-worker-rollback", "", body), http.StatusNotFound)
	for i, table := range tables {
		if got := count(t, f.store, table); got != before[i] {
			t.Fatalf("rejected provisioning changed %s: got %d, want %d", table, got, before[i])
		}
	}
}

func TestProvisionMultiProjectConnectorAtomicAndScoped(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	worker1, worker2 := f.worker(t, one, "First"), f.worker(t, two, "Second")
	project1 := testConnectorGrant{one, worker1, []string{"write", "read"}}
	project2 := testConnectorGrant{two, worker2, []string{"read"}}
	const token, manager = "synthetic-cross-project-connector", "synthetic-local-manager"
	projectManagerGrant(t, f, one, manager)
	body := connectorGrantBody(t, token, project1, project2)

	req := func(method, path, auth, key, worker, input string, status int) map[string]any {
		t.Helper()
		return require(t, request(f.handler, method, path, auth, key, worker, input), status)
	}
	beforeCreds, beforeEvents := count(t, f.store, "credentials"), count(t, f.store, "events")
	req("POST", multiProjectConnectorPath, manager, "deny-manager", "", body, http.StatusForbidden)
	req("POST", multiProjectConnectorPath, f.admin, "reject-duplicate-project", "", connectorGrantBody(t, token, project1, project1), http.StatusBadRequest)

	receipt := req("POST", multiProjectConnectorPath, f.admin, "create-connector", "", body, http.StatusOK)
	credential := receipt["id"].(string)
	replayed := req("POST", multiProjectConnectorPath, f.admin, "create-connector", "", connectorGrantBody(t, token, project2, project1), http.StatusOK)
	if !reflect.DeepEqual(receipt, replayed) {
		t.Fatal("reordered exact grant did not replay")
	}
	if count(t, f.store, "credentials") != beforeCreds+1 || count(t, f.store, "events") != beforeEvents+2 {
		t.Fatal("issuance did not create exactly one credential and one audit event per project")
	}
	for _, project := range []testConnectorGrant{project1, project2} {
		var boundWorker string
		var instanceAdmin, projectManager int
		const query = `SELECT b.worker_id,c.is_admin,g.can_manage FROM connector_credentials b
JOIN credentials c ON c.id=b.credential_id JOIN grants g USING(credential_id,project_id)
WHERE b.credential_id=? AND b.project_id=?`
		if err := f.store.DB().QueryRow(query, credential, project.ProjectID).Scan(&boundWorker, &instanceAdmin, &projectManager); err != nil || boundWorker != project.WorkerID || instanceAdmin != 0 || projectManager != 0 {
			t.Fatal("wrong retained worker or unintended manager privileges", err)
		}
	}

	req("GET", "/api/v1/projects/"+one, token, "", worker1, "", http.StatusOK)
	req("GET", "/api/v1/projects/"+two, token, "", worker2, "", http.StatusOK)
	req("GET", "/api/v1/projects/"+two, token, "", worker1, "", http.StatusForbidden)
	req("POST", "/api/v1/projects/"+one+"/workers", token, "write-one", worker1, `{"name":"first project"}`, http.StatusOK)
	req("POST", "/api/v1/projects/"+two+"/workers", token, "deny-read-only", worker2, `{"name":"second project"}`, http.StatusForbidden)
	req("POST", multiProjectConnectorPath, token, "deny-self-escalation", "", body, http.StatusForbidden)

	req("DELETE", "/api/v1/projects/"+one+"/credentials/"+credential, manager, "revoke-project-one", "", "", http.StatusOK)
	req("GET", "/api/v1/projects/"+one, token, "", worker1, "", http.StatusUnauthorized)
	req("GET", "/api/v1/projects/"+two, token, "", worker2, "", http.StatusOK)
}

// A project manager can change which workers a hand-made connector token acts
// as, without a new token, guarded by the current list.
func TestProjectManagerReplacesConnectorWorkers(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	first, second, other := f.worker(t, one, "First"), f.worker(t, one, "Second"), f.worker(t, two, "Other")
	const token, manager = "synthetic-static-connector", "synthetic-manager"
	created := require(t, request(f.handler, "POST", multiProjectConnectorPath, f.admin, "connector", "",
		connectorGrantBody(t, token, testConnectorGrant{one, first, []string{"read", "write"}}, testConnectorGrant{two, other, []string{"read"}})), http.StatusOK)
	id := created["id"].(string)
	projectManagerGrant(t, f, one, manager)
	path := "/api/v1/projects/" + one + "/credentials/" + id + "/workers"
	body := func(expected, next string) string {
		return `{"expected_worker_ids":` + expected + `,"worker_ids":` + next + `}`
	}
	both := `["` + first + `","` + second + `"]`

	require(t, request(f.handler, "PUT", path, token, "connector-self", first, body(`["`+first+`"]`, both)), http.StatusForbidden)
	require(t, request(f.handler, "PUT", path, manager, "bad-mixed-all", "", body(`["`+first+`"]`, `["*","`+first+`"]`)), http.StatusBadRequest)
	require(t, request(f.handler, "PUT", path, manager, "bad-duplicate", "", body(`["`+first+`"]`, `["`+first+`","`+first+`"]`)), http.StatusBadRequest)
	require(t, request(f.handler, "PUT", path, manager, "stale", "", body(both, `["`+first+`"]`)), http.StatusConflict)
	require(t, request(f.handler, "PUT", path, manager, "other-project-worker", "", body(`["`+first+`"]`, `["`+first+`","`+other+`"]`)), http.StatusNotFound)
	if w := request(f.handler, "GET", "/api/v1/projects/"+one+"/workers", token, "", second, ""); w.Code == http.StatusOK {
		t.Fatal("connector acted as a worker it was not given")
	}
	updated := require(t, request(f.handler, "PUT", path, manager, "add-second", "", body(`["`+first+`"]`, both)), http.StatusOK)
	if updated["outcome"] != "updated" {
		t.Fatal("worker change was not applied", updated)
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+one+"/workers", token, "", second, ""), http.StatusOK)
	again := require(t, request(f.handler, "PUT", path, manager, "add-second-again", "", body(both, both)), http.StatusOK)
	if again["outcome"] != "unchanged" {
		t.Fatal("an unchanged list reported a change", again)
	}
	require(t, request(f.handler, "PUT", path, manager, "all", "", body(both, `["*"]`)), http.StatusOK)
	require(t, request(f.handler, "PUT", "/api/v1/projects/"+two+"/credentials/"+id+"/workers", manager, "not-manager-there", "", body(`["`+other+`"]`, `["*"]`)), http.StatusForbidden)
}

func TestMultiProjectGrantKeepsConcreteAndSoleWildcardSelectors(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	first := f.worker(t, one, "First")
	second := f.worker(t, one, "Second")
	f.worker(t, two, "Other")
	const token = "synthetic-review-multi-project-credential"
	sum := sha256.Sum256([]byte(token))
	beforeEvents := count(t, f.store, "events")
	body, err := json.Marshal(map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "projects": []map[string]any{
		{"project_id": one, "worker_id": first, "additional_worker_ids": []string{second}, "permissions": []string{"read", "write"}},
		{"project_id": two, "worker_id": "*", "permissions": []string{"read"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got := require(t, request(f.handler, "POST", multiProjectConnectorPath, f.admin, "create-distinct-bindings", "", string(body)), http.StatusOK)
	id := got["id"].(string)
	for project, want := range map[string]int{one: 2, two: 1} {
		var n int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM connector_credentials WHERE credential_id=? AND project_id=?`, id, project).Scan(&n); err != nil || n != want {
			t.Fatalf("expected %d retained bindings, got %d: %v", want, n, err)
		}
	}
	if count(t, f.store, "events") != beforeEvents+2 {
		t.Fatal("expected a grant event per active target")
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+one+"/workers", token, "", second, ""), http.StatusOK)
	added := f.worker(t, two, "Added after grant")
	require(t, request(f.handler, "GET", "/api/v1/projects/"+two+"/workers", token, "", added, ""), http.StatusOK)
	personal := connectorGrantBody(t, "synthetic-review-multi-project-personal",
		testConnectorGrant{ProjectID: one, Permissions: []string{"read", "write"}},
		testConnectorGrant{ProjectID: two, Permissions: []string{"read"}})
	person := require(t, request(f.handler, "POST", "/api/v1/operator/browser-credentials", f.admin, "create-personal-grants", "", personal), http.StatusOK)
	var grants int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM grants WHERE credential_id=? AND can_read=1`, person["id"]).Scan(&grants); err != nil || grants != 2 {
		t.Fatal("expected active grants on both projects", grants, err)
	}
}

func TestProjectManagerCreatesAndUpdatesOrdinaryConnectorGrant(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/project-one")
	worker := f.worker(t, project, "Ordinary Worker")
	const manager = "synthetic-ordinary-grant-manager"
	projectManagerGrant(t, f, project, manager)
	sum := sha256.Sum256([]byte("synthetic-ordinary-assigned-connector"))
	path := "/api/v1/projects/" + project + "/credentials"
	body := `{"token_sha256":"` + hex.EncodeToString(sum[:]) + `","permissions":["read"],"connector_worker_id":"` + worker + `"}`
	created := require(t, request(f.handler, "POST", path, manager, "ordinary-connector-create", "", body), http.StatusOK)
	id, ok := created["id"].(string)
	if !ok || id == "" || created["connector_worker_id"] != worker {
		t.Fatal("ordinary connector grant did not retain its worker binding")
	}

	replacement := `{"expected_permissions":["read"],"permissions":["read","write"]}`
	updated := require(t, request(f.handler, "PUT", path+"/"+id, manager, "ordinary-connector-update", "", replacement), http.StatusOK)
	if updated["outcome"] != "updated" || !reflect.DeepEqual(updated["permissions"], []any{"read", "write"}) {
		t.Fatal("ordinary connector grant did not accept its allowed permission update")
	}
}

func TestStaticConnectorWorkersRemainEditableWithOptionalOAuthCatalog(t *testing.T) {
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprintf("oauth-installed=%t", installed), func(t *testing.T) {
			f := setup(t)
			if installed {
				if err := f.store.EnsureOAuthSchema(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			project := f.project(t, "owner/static")
			first, second := f.worker(t, project, "First"), f.worker(t, project, "Second")
			const token = "synthetic-static-edit"
			digest := sha256.Sum256([]byte(token))
			created := require(t, request(f.handler, http.MethodPost, "/api/v1/projects/"+project+"/credentials", f.admin, "static-connector", "",
				fmt.Sprintf(`{"token_sha256":%q,"connector_worker_id":%q,"permissions":["read"]}`, hex.EncodeToString(digest[:]), first)), http.StatusOK)
			id := created["id"].(string)
			path := "/api/v1/projects/" + project + "/credentials/" + id + "/workers"
			updated := require(t, request(f.handler, http.MethodPut, path, f.admin, "replace-static-workers", "",
				fmt.Sprintf(`{"expected_worker_ids":[%q],"worker_ids":[%q]}`, first, second)), http.StatusOK)
			if !reflect.DeepEqual(updated["worker_ids"], []any{second}) {
				t.Fatal("static connector's ordinary worker update receipt differs")
			}
			list := require(t, request(f.handler, http.MethodGet, "/api/v1/projects/"+project+"/credentials", f.admin, "", "", ""), http.StatusOK)
			var workers any
			for _, item := range list["items"].([]any) {
				entry := item.(map[string]any)
				if entry["id"] == id {
					workers = entry["worker_ids"]
					break
				}
			}
			if !reflect.DeepEqual(workers, []any{second}) {
				t.Fatal("current static connector roster does not contain exactly the replacement worker")
			}
			require(t, request(f.handler, http.MethodGet, "/api/v1/projects/"+project,
				token, "", second, ""), http.StatusOK)
		})
	}
}

func TestConnectorProjectCapacityPreservesExistingProjectRegrant(t *testing.T) {
	f := setup(t)
	var nextRepo int64
	f.handler = server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		nextRepo++
		return server.RepositoryIdentity{ID: nextRepo, FullName: repository}, nil
	}))
	var grants []testConnectorGrant
	for i := 0; i < core.MaxConnectorProjects; i++ {
		project := f.project(t, fmt.Sprintf("owner/project-%d", i))
		grants = append(grants, testConnectorGrant{project, "*", []string{"read"}})
	}
	const token = "synthetic-connector-at-capacity"
	created := require(t, request(f.handler, http.MethodPost, multiProjectConnectorPath, f.admin, "create-at-limit", "",
		connectorGrantBody(t, token, grants...)), http.StatusOK)
	id := created["id"].(string)
	endpoint := func(project string) string { return "/api/v1/projects/" + project + "/credentials/" + id }
	other := f.project(t, "owner/extra-project")
	const body = `{"permissions":["read"],"worker_ids":["*"]}`
	got := require(t, request(f.handler, http.MethodPost, endpoint(other), f.admin, "too-many-projects", "", body), http.StatusConflict)
	if failure, ok := got["error"].(map[string]any); !ok || failure["code"] != "connector_project_limit" {
		t.Fatalf("expected typed connector capacity refusal: %v", got)
	}
	var grantsRetained int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM grants WHERE credential_id=?", id).Scan(&grantsRetained); err != nil || grantsRetained != core.MaxConnectorProjects {
		t.Fatal("refusal changed retained projects", grantsRetained, err)
	}
	resumed := grants[0].ProjectID
	worker := f.worker(t, resumed, "Continuously enrolled worker")
	require(t, request(f.handler, http.MethodDelete, endpoint(resumed), f.admin, "withdraw-one", "", ""), http.StatusOK)
	require(t, request(f.handler, http.MethodPost, endpoint(resumed), f.admin, "regrant-same-project", "", body), http.StatusOK)
	require(t, request(f.handler, http.MethodGet, "/api/v1/projects/"+resumed+"/workers", token, "", worker, ""), http.StatusOK)
}
