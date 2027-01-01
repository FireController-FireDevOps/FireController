package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func (f *fixture) grantWith(t *testing.T, project, token, body string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(token))
	value := require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/credentials", f.admin, core.NewID("key"), "", `{"token_sha256":"`+hex.EncodeToString(sum[:])+`",`+body+`}`), 200)
	return value["id"].(string)
}

func errorCode(t *testing.T, value map[string]any) string {
	t.Helper()
	failure, _ := value["error"].(map[string]any)
	code, _ := failure["code"].(string)
	return code
}

func TestProjectCursorKeepsArchiveFilter(t *testing.T) {
	f := setup(t)
	f.project(t, "owner/one")
	f.project(t, "owner/two")
	const path = "/api/v1/projects?limit=1"
	for _, filter := range []string{"", "&include_archived=true"} {
		page := require(t, request(f.handler, "GET", path+filter, f.admin, "", "", ""), 200)
		next := path + "&cursor=" + page["cursor"].(string)
		require(t, request(f.handler, "GET", next+filter, f.admin, "", "", ""), 200)
		if filter == "" {
			next += "&include_archived=true"
		}
		require(t, request(f.handler, "GET", next, f.admin, "", "", ""), 400)
	}
}

func TestProjectRegistrationRechecksCreatorAndLimitsDiscovery(t *testing.T) {
	f := setup(t)
	one := f.project(t, "owner/one")
	worker := f.worker(t, one, "First")
	f.project(t, "owner/two")
	manager := "synthetic-registration-manager"
	id := projectManagerGrant(t, f, one, manager)
	connector := "synthetic-registration-connector"
	f.grantWith(t, one, connector, `"permissions":["read"],"connector_worker_id":"`+worker+`"`)
	const path = "/api/v1/projects"
	const create = `{"name":"New","repository":"owner/three","worker_name":"First"}`
	require(t, request(f.handler, "POST", path, connector, "refuse-connector", "", create), 403)
	if items := require(t, request(f.handler, "GET", path, connector, "", "", ""), 200)["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != one {
		t.Fatal("connector did not see exactly its own project", items)
	}
	duplicate := require(t, request(f.handler, "POST", path, manager, "duplicate", "", `{"name":"Duplicate","repository":"owner/two"}`), 409)
	if errorCode(t, duplicate) != "repository_already_configured" || duplicate["error"].(map[string]any)["details"] != nil {
		t.Fatal("unexpected repository conflict detail", duplicate)
	}
	created := require(t, request(f.handler, "POST", path, manager, "register", "", create), 200)
	if created["manager_credential_id"] != id || created["worker_id"] == nil {
		t.Fatal("missing manager or first worker", created)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE grants SET can_manage=0 WHERE credential_id=?`, id); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "POST", path, manager, "register", "", create), 403)
}

func withJobs(t *testing.T, f *fixture) {
	t.Helper()
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := inbox.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	jobs.Register(f.handler.(*http.ServeMux), f.store)
}

// A manager registers, shares, archives and deletes a project without the
// instance administrator; other credentials cannot.
func TestManagerProjectLifecycle(t *testing.T) {
	f := setup(t)
	withJobs(t, f)
	base := f.project(t, "owner/one")
	baseWorker := f.worker(t, base, "Claude")
	manager, writer, connector := "manager-token-0123456789abcdef0123456789", "writer-token-0123456789abcdef01234567890", "connector-token-0123456789abcdef012345678"
	managerID := f.grantWith(t, base, manager, `"permissions":["manage"]`)
	f.grant(t, base, writer, true)
	connectorID := f.grantWith(t, base, connector, `"permissions":["read","write"],"connector_worker_id":"`+baseWorker+`"`)
	create := `{"name":"Two","repository":"owner/two","worker_name":"Overseer"}`

	if code := errorCode(t, require(t, request(f.handler, "POST", "/api/v1/projects", writer, "c0", "", create), 403)); code != "forbidden" {
		t.Fatalf("writer created a project: %s", code)
	}
	require(t, request(f.handler, "POST", "/api/v1/projects", connector, "c0", "", create), 403)
	created := require(t, request(f.handler, "POST", "/api/v1/projects", manager, "c1", "", create), 200)
	project, overseer := created["id"].(string), created["worker_id"].(string)
	if created["manager_credential_id"] != managerID || overseer == "" {
		t.Fatalf("creation receipt: %v", created)
	}
	if again := require(t, request(f.handler, "POST", "/api/v1/projects", manager, "c1", "", create), 200); again["id"] != project {
		t.Fatal("replay created another project")
	}
	duplicate := require(t, request(f.handler, "POST", "/api/v1/projects", manager, "c2", "", `{"name":"One","repository":"owner/one"}`), 409)
	if errorCode(t, duplicate) != "repository_already_configured" || duplicate["error"].(map[string]any)["details"] != nil {
		t.Fatalf("a manager learned another project's identity: %v", duplicate)
	}
	if items := require(t, request(f.handler, "GET", "/api/v1/projects", manager, "", "", ""), 200)["items"].([]any); len(items) != 2 {
		t.Fatalf("manager sees %d projects", len(items))
	}
	if items := require(t, request(f.handler, "GET", "/api/v1/projects", writer, "", "", ""), 200)["items"].([]any); len(items) != 1 {
		t.Fatalf("writer sees %d projects", len(items))
	}

	// Add the existing connector to the new project as its worker.
	add := "/api/v1/projects/" + project + "/credentials/" + connectorID
	require(t, request(f.handler, "POST", add, manager, "a0", "", `{"permissions":["read","write"]}`), 400)
	require(t, request(f.handler, "POST", add, manager, "a1", "", `{"permissions":["read","write"],"worker_ids":["`+overseer+`"]}`), 200)
	require(t, request(f.handler, "POST", add, manager, "a2", "", `{"permissions":["read"],"worker_ids":["*"]}`), 409)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/jobs", connector, "j1", overseer, `{"title":"hello"}`), 201)
	listed := require(t, request(f.handler, "GET", "/api/v1/projects/"+project+"/credentials", manager, "", "", ""), 200)["items"].([]any)
	for _, row := range listed {
		if created, _ := row.(map[string]any)["created_at"].(string); created == "" {
			t.Fatal("missing creation time")
		}
	}
	if len(listed) != 2 {
		t.Fatalf("credentials: %v", listed)
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+project+"/credentials", connector, "", overseer, ""), 403)

	// Labels name a credential everywhere it has access; they grant nothing.
	labelPath := "/api/v1/projects/" + project + "/credentials/" + connectorID + "/label"
	require(t, request(f.handler, "PUT", labelPath, writer, "l0", "", `{"label":"Generic"}`), 403)
	require(t, request(f.handler, "PUT", labelPath, manager, "l1", "", `{"label":" padded "}`), 400)
	require(t, request(f.handler, "PUT", labelPath, manager, "l2", "", `{"label":"Generic ChatGPT"}`), 200)
	foundLabel := false
	for _, item := range require(t, request(f.handler, "GET", "/api/v1/projects/"+base+"/credentials", manager, "", "", ""), 200)["items"].([]any) {
		if row := item.(map[string]any); row["id"] == connectorID {
			foundLabel = row["label"] == "Generic ChatGPT"
		}
	}
	if !foundLabel {
		t.Fatal("label not shown in another project")
	}
	require(t, request(f.handler, "PUT", "/api/v1/projects/"+project+"/credentials/credential_missing/label", manager, "l3", "", `{"label":"x"}`), 404)

	// A credential the manager shares no project with stays hidden.
	other := f.project(t, "owner/three")
	strangerID := f.grantWith(t, other, "stranger-token-0123456789abcdef0123456789", `"permissions":["read"]`)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/credentials/"+strangerID, manager, "a3", "", `{"permissions":["read"]}`), 404)

	// Archive: hidden and read-only, then restored.
	archived := require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/archive", manager, "r1", "", `{}`), 200)
	if archived["outcome"] != "archived" {
		t.Fatalf("archive: %v", archived)
	}
	if code := errorCode(t, require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/jobs", connector, "j2", overseer, `{"title":"x"}`), 409)); code != "project_archived" {
		t.Fatalf("archived write: %s", code)
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+project+"/jobs", connector, "", overseer, ""), 200)
	if items := require(t, request(f.handler, "GET", "/api/v1/projects", manager, "", "", ""), 200)["items"].([]any); len(items) != 1 {
		t.Fatal("archived project still listed")
	}
	if items := require(t, request(f.handler, "GET", "/api/v1/projects?include_archived=true", manager, "", "", ""), 200)["items"].([]any); len(items) != 2 {
		t.Fatal("archived project missing with include_archived")
	}
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/restore", writer, "r2", "", `{}`), 403)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/restore", manager, "r2", "", `{}`), 200)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/jobs", connector, "j3", overseer, `{"title":"y"}`), 201)

	// Delete removes everything, including rows that retention triggers
	// guard and child rows without a project column, and nothing else.
	for _, statement := range []string{
		`CREATE TABLE zz_parent(id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES projects(id))`,
		`CREATE TABLE zz_child(parent_id TEXT NOT NULL REFERENCES zz_parent(id))`,
		`CREATE TRIGGER zz_child_retain BEFORE DELETE ON zz_child BEGIN SELECT RAISE(ABORT,'retained'); END`,
		`INSERT INTO zz_parent VALUES('gone','` + project + `'),('kept','` + base + `')`,
		`INSERT INTO zz_child VALUES('gone'),('kept')`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	onlyHere := f.grantWith(t, project, "only-here-token-0123456789abcdef012345678", `"permissions":["read"]`)
	require(t, request(f.handler, "DELETE", "/api/v1/projects/"+project, manager, "d0", "", `{"confirm_handle":"one"}`), 400)
	deleted := require(t, request(f.handler, "DELETE", "/api/v1/projects/"+project, manager, "d1", "", `{"confirm_handle":"two"}`), 200)
	if deleted["outcome"] != "deleted" {
		t.Fatalf("delete: %v", deleted)
	}
	if replay := require(t, request(f.handler, "DELETE", "/api/v1/projects/"+project, manager, "d1", "", `{"confirm_handle":"two"}`), 200); replay["snapshot"] != deleted["snapshot"] {
		t.Fatal("delete replay differs")
	}
	if _, err := os.Stat(filepath.Join(f.dir, deleted["snapshot"].(string))); err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	for table, want := range map[string]int{"zz_parent": 1, "zz_child": 1, "projects": 2, "project_handles": 2} {
		if n := count(t, f.store, table); n != want {
			t.Fatalf("%s rows=%d want %d", table, n, want)
		}
	}
	var triggers, revoked int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type='trigger' AND name='zz_child_retain'`).Scan(&triggers); err != nil || triggers != 1 {
		t.Fatalf("retention trigger not restored: %d %v", triggers, err)
	}
	if err := f.store.DB().QueryRow(`SELECT revoked FROM credentials WHERE id=?`, onlyHere).Scan(&revoked); err != nil || revoked != 1 {
		t.Fatalf("orphaned credential not revoked: %d %v", revoked, err)
	}
	require(t, request(f.handler, "GET", "/api/v1/projects/"+base+"/jobs", connector, "", baseWorker, ""), 200)
	// The repository is free again.
	require(t, request(f.handler, "POST", "/api/v1/projects", manager, "c3", "", `{"name":"Two","repository":"owner/two"}`), 200)
}

func TestOperationsHomeRefusalPreservesDeletionSnapshots(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	if _, err := f.store.DB().Exec(`INSERT INTO instance_health_settings VALUES (1, ?, 'fixture', '2026-10-20T00:00:00Z')`, project); err != nil {
		t.Fatal(err)
	}
	handle := require(t, request(f.handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200)["handle"].(string)
	result := require(t, request(f.handler, "DELETE", "/api/v1/projects/"+project, f.admin, "delete-home", "", `{"confirm_handle":"`+handle+`"}`), 409)
	if errorCode(t, result) != "project_is_operations_home" {
		t.Fatal(result)
	}
	entries, err := os.ReadDir(filepath.Join(f.dir, "project-deletions"))
	if (err != nil && !os.IsNotExist(err)) || len(entries) != 0 {
		t.Fatalf("a refused delete rotated the snapshots: %v %v", entries, err)
	}
}
