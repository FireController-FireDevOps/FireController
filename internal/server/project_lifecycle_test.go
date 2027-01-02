package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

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
	create := `{"name":"Two","repository":"owner/two","worker_name":"Overseer","worker_type":"permanent"}`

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

func TestWorkerRestoreAndWakeClear(t *testing.T) {
	f := setup(t)
	withJobs(t, f)
	project := f.project(t, "owner/one")
	worker := f.worker(t, project, "Overseer")
	base := "/api/v1/projects/" + project + "/workers/" + worker
	require(t, request(f.handler, "PUT", base+"/wake-location", f.admin, "w1", worker, `{"kind":"codex","host":"h","target":"01a1fb81-dc7a-7f33-bdee-000000000001"}`), 200)
	if cleared := require(t, request(f.handler, "DELETE", base+"/wake-location", f.admin, "w2", "", `{}`), 200); cleared["outcome"] != "cleared" {
		t.Fatalf("clear: %v", cleared)
	}
	if again := require(t, request(f.handler, "DELETE", base+"/wake-location", f.admin, "w3", "", `{}`), 200); again["outcome"] != "unchanged" {
		t.Fatalf("second clear: %v", again)
	}
	require(t, request(f.handler, "POST", base+"/retire", f.admin, "r1", "", `{}`), 200)
	f.worker(t, project, "Overseer")
	if code := errorCode(t, require(t, request(f.handler, "POST", base+"/restore", f.admin, "r2", "", `{}`), 409)); code != "worker_already_configured" {
		t.Fatalf("restore over an active name: %s", code)
	}
}

func TestBrowserSignInWithArchivedProject(t *testing.T) {
	f := browserActionsFixture(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	active, archived := f.project(t, "owner/one"), f.project(t, "owner/two")
	base := "/api/v1/projects/" + archived
	manager, writer := "archived-manager-token-0123456789abcdef", "archived-writer-token-0123456789abcdef"
	f.grantWith(t, archived, manager, `"permissions":["manage"]`)
	f.grant(t, archived, writer, true)
	require(t, request(f.handler, "POST", base+"/archive", f.admin, "archive", "", `{}`), 200)

	// The deployment trial signs into each active project with switching on.
	id := strings.Repeat("a", 32)
	session := "/api/v1/projects/" + active + "/browser-session"
	login := browserRequest(f, "POST", session, f.admin, "", `{"session_id":"`+id+`","project_switching":true}`, "localhost")
	require(t, login, 200)
	cookie := login.Result().Cookies()[0]
	require(t, browserRequest(f, "GET", session, "", id, "", "localhost", cookie), 200)
	require(t, serveBrowserAction(f, browserActionRequest(f, "POST", session+"/renew", id, cookie, "", "", `{}`)), 200)

	// Only a manager can restore. Nobody can bypass the archive for ordinary writes.
	readID, manageID := strings.Repeat("b", 32), strings.Repeat("c", 32)
	readCookie := browserLogin(t, f, archived, writer, readID, "localhost")
	require(t, serveBrowserAction(f, browserActionRequest(f, "POST", base+"/restore", readID, readCookie, "", "denied", `{}`)), 403)
	manageCookie := browserActionsLogin(t, f, archived, manager, manageID, true)
	write := func(path, key, body string, status int) map[string]any {
		t.Helper()
		return require(t, serveBrowserAction(f, browserActionRequest(f, "POST", base+path, manageID, manageCookie, "", key, body)), status)
	}
	if code := errorCode(t, write("/workers", "blocked", `{"name":"Other"}`, 409)); code != "project_archived" {
		t.Fatalf("archived write: %s", code)
	}
	write("/restore", "restore", `{}`, 200)
	write("/workers", "allowed", `{"worker_type":"permanent","name":"Other"}`, 200)
}

// A manager's browser session can use the settings lifecycle panels; a
// writer's cannot, and neither reaches them through another path.
func TestBrowserManagerLifecycleRoutes(t *testing.T) {
	f := browserActionsFixture(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	project := f.project(t, "owner/one")
	manager, writer := "browser-lifecycle-manager-token-0123456789", "browser-lifecycle-writer-token-01234567890"
	f.grantWith(t, project, manager, `"permissions":["manage"]`)
	writerID := f.grantWith(t, project, writer, `"any_worker":true,"permissions":["read","write"]`)
	base := "/api/v1/projects/" + project
	writerCookie := browserActionsLogin(t, f, project, writer, strings.Repeat("a", 32), false)
	for _, call := range [][2]string{{"GET", base + "/credentials"}, {"POST", base + "/archive"}, {"POST", base + "/workers"}, {"DELETE", base + "/credentials/" + writerID}, {"PUT", base + "/credentials/" + writerID}} {
		require(t, serveBrowserAction(f, browserActionRequest(f, call[0], call[1], strings.Repeat("a", 32), writerCookie, "", "w-"+call[0]+call[1][len(base):], `{"name":"X"}`)), 403)
	}
	cookie := browserActionsLogin(t, f, project, manager, strings.Repeat("b", 32), true)
	act := func(method, path, key, body string, status int) map[string]any {
		t.Helper()
		return require(t, serveBrowserAction(f, browserActionRequest(f, method, path, strings.Repeat("b", 32), cookie, "", key, body)), status)
	}
	if items := act("GET", base+"/credentials", "", "", 200)["items"].([]any); len(items) != 2 {
		t.Fatalf("credentials: %v", items)
	}
	worker := act("POST", base+"/workers", "m1", `{"worker_type":"permanent","name":"Helper"}`, 200)["id"].(string)
	act("POST", base+"/archive", "m2", `{}`, 200)
	act("POST", base+"/workers", "m3", `{"worker_type":"permanent","name":"Other"}`, 409)
	act("POST", base+"/restore", "m4", `{}`, 200)
	act("PUT", base+"/credentials/"+writerID+"/label", "m45", `{"label":"Writer"}`, 200)
	if got := act("PUT", base+"/credentials/"+writerID, "m46", `{"expected_permissions":["read","write"],"permissions":["manage"]}`, 200); got["outcome"] != "updated" {
		t.Fatal("browser access change:", got)
	}
	act("PUT", base+"/credentials/"+writerID, "m47", `{"expected_permissions":["read","write"],"permissions":["read"]}`, 409)
	act("DELETE", base+"/credentials/"+writerID, "m5", `{}`, 200)
	act("POST", base+"/workers/"+worker+"/retire", "m6", `{}`, 200)
	act("POST", base+"/workers/"+worker+"/restore", "m7", `{}`, 200)
	if act("DELETE", base, "m8", `{"confirm_handle":"project"}`, 200)["outcome"] != "deleted" {
		t.Fatal("browser delete failed")
	}
}

// After a GitHub transfer or rename the project follows the new full name of
// the same repository ID; a different repository is refused and a writer
// cannot change it.
func TestProjectFollowsRepositoryTransfer(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	other := f.project(t, "owner/two")
	path := "/api/v1/projects/" + project + "/repository"
	writer := "writer-token-0123456789abcdef0123456789ab"
	f.grant(t, project, writer, true)
	require(t, request(f.handler, "POST", path, writer, "w1", "", `{"repository":"neworg/one"}`), 403)
	require(t, request(f.handler, "POST", path, f.admin, "b1", "", `{"repository":"no-slash"}`), 400)
	if failure, ok := require(t, request(f.handler, "POST", path, f.admin, "m1", "", `{"repository":"owner/two"}`), 409)["error"].(map[string]any); !ok || failure["code"] != "repository_identity_mismatch" {
		t.Fatal("other repository accepted:", failure)
	}
	calls := f.calls.Load()
	moved := require(t, request(f.handler, "POST", path, f.admin, "m2", "", `{"repository":"neworg/one"}`), 200)
	if moved["outcome"] != "updated" || moved["repository"] != "neworg/one" || moved["previous_repository"] != "owner/one" {
		t.Fatal("follow:", moved)
	}
	f.offline.Store(true)
	replay := require(t, request(f.handler, "POST", path, f.admin, "m2", "", `{"repository":"neworg/one"}`), 200)
	if !reflect.DeepEqual(moved, replay) || f.calls.Load() != calls+1 {
		t.Fatal("provider queried on exact receipt recovery", replay)
	}
	if failure, ok := require(t, request(f.handler, "POST", path, f.admin, "m2", "", `{"repository":"other/one"}`), 409)["error"].(map[string]any); !ok || failure["code"] != "idempotency_conflict" {
		t.Fatal(failure)
	}
	f.offline.Store(false)
	if again := require(t, request(f.handler, "POST", path, f.admin, "m3", "", `{"repository":"neworg/one"}`), 200); again["outcome"] != "unchanged" {
		t.Fatal("repeat:", again)
	}
	if got := require(t, request(f.handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200); got["repository"] != "neworg/one" {
		t.Fatal("project still shows", got["repository"])
	}
	require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/archive", f.admin, "archive", "", `{}`), 200)
	prior := f.calls.Load()
	// Canonical ProjectLifecycle explicitly permits a manager to follow a
	// repository rename even while archived; ordinary writes remain barred.
	if moved := require(t, request(f.handler, "POST", path, f.admin, "archived", "", `{"repository":"third/one"}`), 200); moved["repository"] != "third/one" || f.calls.Load() != prior+1 {
		t.Fatal("archived lifecycle transfer failed", moved)
	}
	if got := require(t, request(f.handler, "GET", "/api/v1/projects/"+other, f.admin, "", "", ""), 200); got["repository"] != "owner/two" {
		t.Fatal("other project changed", got["repository"])
	}
}

func TestProjectRepositoryTransferRejectsStaleConcurrentResolution(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	path := "/api/v1/projects/" + project + "/repository"
	started, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	handler := server.New(f.store, server.WithRepositoryResolver(func(ctx context.Context, repository string) (server.RepositoryIdentity, error) {
		if repository == "slow/one" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return server.RepositoryIdentity{}, ctx.Err()
			}
		}
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	result := make(chan int, 1)
	go func() { result <- request(handler, "POST", path, f.admin, "old", "", `{"repository":"slow/one"}`).Code }()
	select {
	case <-started:
	case code := <-result:
		t.Fatalf("slow verification was refused before provider: %d", code)
	case <-time.After(5 * time.Second):
		t.Fatal("slow verification did not reach provider")
	}
	require(t, request(handler, "POST", path, f.admin, "new", "", `{"repository":"new/one"}`), 200)
	release <- struct{}{}
	select {
	case code := <-result:
		if code != http.StatusConflict {
			t.Fatalf("stale concurrent response: %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("stale verification did not return")
	}
	if got := require(t, request(handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200); got["repository"] != "new/one" {
		t.Fatal(got)
	}
}

func TestProjectRepositoryTransferManagerAuthorityAtReceiptAndCommit(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	const manager = "manager-token-0123456789abcdef01234567"
	digest := sha256.Sum256([]byte(manager))
	grant := func(id, key string) string {
		return require(t, request(f.handler, "POST", "/api/v1/projects/"+id+"/credentials", f.admin, key, "", `{"token_sha256":"`+hex.EncodeToString(digest[:])+`","any_worker":true,"permissions":["manage"]}`), 200)["id"].(string)
	}
	id := grant(project, "manager")
	// Preserve canonical last-personal-manager protection while downgrading this manager.
	f.grantWith(t, project, "other-manager-token-0123456789abcdef", `"permissions":["manage"]`)

	path := "/api/v1/projects/" + project + "/repository"
	body := `{"repository":"neworg/one"}`
	require(t, request(f.handler, "POST", path, manager, "rename", "", body), 200)
	revoke := func() {
		require(t, request(f.handler, "PUT", "/api/v1/projects/"+project+"/credentials/"+id, f.admin, "downgrade", "", `{"expected_permissions":["read","write","manage"],"permissions":["read"]}`), 200)
	}
	handler := server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, repository string) (server.RepositoryIdentity, error) {
		revoke()
		return server.RepositoryIdentity{ID: 1, FullName: repository}, nil
	}))
	require(t, request(handler, "POST", path, manager, "race", "", `{"repository":"another/one"}`), 403)
	prior := f.calls.Load()
	require(t, request(f.handler, "POST", path, manager, "rename", "", body), 403)
	if f.calls.Load() != prior {
		t.Fatal("revoked manager reached provider")
	}
	if got := require(t, request(f.handler, "GET", "/api/v1/projects/"+project, f.admin, "", "", ""), 200); got["repository"] != "neworg/one" {
		t.Fatal(got)
	}
}

// The website links a project's name to its public page only while there is one.
func TestProjectSaysWhenItIsPublished(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	other := f.project(t, "owner/two")
	asks := true
	get := func(path string) map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+f.admin)
		if asks {
			r.Header.Set("X-FC-Project-Published", "1")
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		return require(t, w, 200)
	}
	published := func(id string) bool {
		t.Helper()
		detail := get("/api/v1/projects/" + id)
		value, present := detail["published"]
		if !asks && present {
			t.Fatalf("unexpected published field in project: %v", detail)
		}
		for _, item := range get("/api/v1/projects")["items"].([]any) {
			row := item.(map[string]any)
			if row["id"] != id {
				continue
			}
			if listed, ok := row["published"]; ok != present || listed != value {
				t.Fatalf("the list and the project disagree: %v, %v", row, detail)
			}
			return value == true
		}
		t.Fatalf("project %s missing from list", id)
		return false
	}
	if published(project) {
		t.Fatal("a project that was never published says it is")
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := f.store.DB().Exec(statement, project); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO project_publications(project_id,revision,slug,enabled,manifest_json,round_salt,generation,public_revision,public_updated_at,refresh_error) VALUES(?,1,'one',1,'{}','','',1,'','')`)
	if !published(project) || published(other) {
		t.Fatal("want only the published project to say so")
	}
	if asks = false; published(project) {
		t.Fatal("a client that did not ask was told, which older ones refuse")
	}
	asks = true
	exec(`UPDATE project_publications SET enabled=0 WHERE project_id=?`)
	if published(project) {
		t.Fatal("an unpublished project still says it is published")
	}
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
