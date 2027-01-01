package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func projectManagerGrant(t *testing.T, f *fixture, project, token string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(token))
	v := require(t, request(f.handler, "POST", "/api/v1/projects/"+project+"/credentials", f.admin, core.NewID("key"), "", `{"token_sha256":"`+hex.EncodeToString(sum[:])+`","permissions":["manage"]}`), http.StatusOK)
	return v["id"].(string)
}

func TestProjectManagerDelegatesOnlyItsProjectAndCannotCreateInstanceAuthority(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	manager := "synthetic-project-manager-token"
	id := projectManagerGrant(t, f, one, manager)
	var read, write, manage, admin int
	if err := f.store.DB().QueryRow(`SELECT g.can_read,g.can_write,g.can_manage,c.is_admin FROM grants g JOIN credentials c ON c.id=g.credential_id WHERE g.credential_id=? AND g.project_id=?`, id, one).Scan(&read, &write, &manage, &admin); err != nil || read != 1 || write != 1 || manage != 1 || admin != 0 {
		t.Fatal("management did not imply project read/write only", err)
	}
	sum := sha256.Sum256([]byte("synthetic-delegated-manager"))
	body := `{"token_sha256":"` + hex.EncodeToString(sum[:]) + `","permissions":["read","write","manage"]}`
	v := require(t, request(f.handler, "POST", "/api/v1/projects/"+one+"/credentials", manager, "delegate-same-project", "", body), 200)
	child := v["id"].(string)
	if err := f.store.DB().QueryRow(`SELECT is_admin FROM credentials WHERE id=?`, child).Scan(&admin); err != nil || admin != 0 {
		t.Fatal("delegation created global administration", err)
	}
	require(t, request(f.handler, "POST", "/api/v1/projects/"+two+"/credentials", manager, "not-other-project", "", body), 403)
	// A manager may register a project and manages only that new project; it
	// gains no instance authority and still sees only its own projects.
	created := require(t, request(f.handler, "POST", "/api/v1/projects", manager, "own-create", "", `{"name":"Other","repository":"owner/three"}`), 200)
	if err := f.store.DB().QueryRow(`SELECT is_admin FROM credentials WHERE id=?`, id).Scan(&admin); err != nil || admin != 0 {
		t.Fatal("project registration created global administration", err)
	}
	if items := require(t, request(f.handler, "GET", "/api/v1/projects", manager, "", "", ""), 200)["items"].([]any); len(items) != 2 || items[0].(map[string]any)["id"] == two || items[1].(map[string]any)["id"] == two {
		t.Fatalf("manager listed projects outside its grants: %v (created %v)", items, created["id"])
	}
	writer := "synthetic-ordinary-project-writer"
	f.grant(t, one, writer, true)
	require(t, request(f.handler, "POST", "/api/v1/projects", writer, "writer-cannot-create", "", `{"name":"Four","repository":"owner/four"}`), 403)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+one+"/credentials", writer, "writer-cannot-delegate", "", body), 403)
	// Same-key replay must be reauthorized after management is withdrawn.
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_manage=0 WHERE credential_id=?`, id); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "POST", "/api/v1/projects/"+one+"/credentials", manager, "delegate-same-project", "", body), 403)
}

func TestProjectManagerRevocationPreservesAnotherProjectsSharedGrant(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	manager := "synthetic-project-manager-token"
	projectManagerGrant(t, f, one, manager)
	shared := "synthetic-shared-project-token"
	id := f.grant(t, one, shared, true)
	if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES(?,?,1,1)`, id, two); err != nil {
		t.Fatal(err)
	}
	before := count(t, f.store, "events")
	path := "/api/v1/projects/" + one + "/credentials/" + id
	require(t, request(f.handler, "DELETE", path, manager, "revoke-own-project", "", ""), 200)
	require(t, request(f.handler, "GET", "/api/v1/projects/"+one, shared, "", "", ""), 403)
	require(t, request(f.handler, "GET", "/api/v1/projects/"+two, shared, "", "", ""), 200)
	var revoked int
	if err := f.store.DB().QueryRow(`SELECT revoked FROM credentials WHERE id=?`, id).Scan(&revoked); err != nil || revoked != 0 {
		t.Fatal("revocation affected other project", err)
	}
	if count(t, f.store, "events") != before+1 {
		t.Fatal("revocation audit missing")
	}
	require(t, request(f.handler, "DELETE", path, manager, "another-key-same-revocation", "", ""), 200)
	if count(t, f.store, "events") != before+1 {
		t.Fatal("already withdrawn grant produced another event")
	}
	foreign := "synthetic-foreign-project-token"
	foreignID := f.grant(t, two, foreign, true)
	require(t, request(f.handler, "DELETE", "/api/v1/projects/"+one+"/credentials/"+foreignID, manager, "not-foreign-credential", "", ""), 404)
	require(t, request(f.handler, "GET", "/api/v1/projects/"+two, foreign, "", "", ""), 200)
}

func TestProjectManagerBrowserAppearanceCeilingAndDowngrade(t *testing.T) {
	f := browserActionsFixture(t)
	p := f.project(t, "owner/one")
	worker := f.worker(t, p, "Owner")
	manager := "synthetic-project-manager-token"
	credential := projectManagerGrant(t, f, p, manager)
	session := strings.Repeat("e", 32)
	cookie := browserActionsLogin(t, f, p, manager, session, true)
	body := `{"expected_revision":0,"presentation":{"name":"Owned project"}}`
	r := browserActionRequest(f, "PUT", "/api/v1/projects/"+p+"/presentation", session, cookie, worker, "owner-appearance", body)
	require(t, serveBrowserAction(f, r), 200)
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_manage=0 WHERE credential_id=?`, credential); err != nil {
		t.Fatal(err)
	}
	r = browserActionRequest(f, "PUT", "/api/v1/projects/"+p+"/presentation", session, cookie, worker, "owner-appearance", body)
	require(t, serveBrowserAction(f, r), 403)
	// An original writer cookie must not acquire appearance authority later.
	id := strings.Repeat("f", 32)
	plain := browserActionsLogin(t, f, p, manager, id, false)
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_manage=1 WHERE credential_id=?`, credential); err != nil {
		t.Fatal(err)
	}
	r = browserActionRequest(f, "PUT", "/api/v1/projects/"+p+"/presentation", id, plain, worker, "no-cookie-elevation", body)
	require(t, serveBrowserAction(f, r), 403)
}

func TestProjectManagerChangesExistingGrantWithExactPermissionCAS(t *testing.T) {
	f := setup(t)
	one, two := f.project(t, "owner/one"), f.project(t, "owner/two")
	manager := "synthetic-project-manager-token"
	projectManagerGrant(t, f, one, manager)
	token := "synthetic-retained-worker-token"
	id := f.grant(t, one, token, true)
	var principal, hash string
	if err := f.store.DB().QueryRow(`SELECT principal_id,token_sha256 FROM credentials WHERE id=?`, id).Scan(&principal, &hash); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/projects/" + one + "/credentials/" + id
	body := `{"expected_permissions":["write","read"],"permissions":["manage"]}`
	before := count(t, f.store, "events")
	v := require(t, request(f.handler, "PUT", path, manager, "retain-identity-promote", "", body), 200)
	if v["outcome"] != "updated" {
		t.Fatal("grant was not updated")
	}
	var afterPrincipal, afterHash string
	var admin int
	if err := f.store.DB().QueryRow(`SELECT principal_id,token_sha256,is_admin FROM credentials WHERE id=?`, id).Scan(&afterPrincipal, &afterHash, &admin); err != nil || principal != afterPrincipal || hash != afterHash || admin != 0 {
		t.Fatal("role edit replaced or globally elevated identity", err)
	}
	if count(t, f.store, "events") != before+1 {
		t.Fatal("management edit was not audited")
	}
	// The retained credential now administers this project's grants itself.
	sum := sha256.Sum256([]byte("synthetic-delegation-after-promotion"))
	require(t, request(f.handler, "POST", "/api/v1/projects/"+one+"/credentials", token, "promoted-client-own-project", "", `{"token_sha256":"`+hex.EncodeToString(sum[:])+`","permissions":["read"]}`), 200)
	if items := require(t, request(f.handler, "GET", "/api/v1/projects", token, "", "", ""), 200)["items"].([]any); len(items) != 1 || items[0].(map[string]any)["id"] != one {
		t.Fatalf("client listed projects outside its grants: %v", items)
	}
	require(t, request(f.handler, "PUT", path, manager, "stale-permission-guard", "", body), 409)
	stale := request(f.handler, "PUT", path, manager, "another-stale-permission-guard", "", body)
	if !strings.Contains(stale.Body.String(), "current_permissions") || strings.Contains(stale.Body.String(), hash) {
		t.Fatal("stale conflict omitted safe permission detail or leaked credential hash")
	}
	// Equivalent normalized requests replay without changing the grant or its audit.
	require(t, request(f.handler, "PUT", path, manager, "retain-identity-promote", "", `{"expected_permissions":["read","write"],"permissions":["read","write","manage"]}`), 200)
	audits := count(t, f.store, "events")
	unchanged := require(t, request(f.handler, "PUT", path, manager, "already-same-role", "", `{"expected_permissions":["manage"],"permissions":["read","write","manage"]}`), 200)
	if unchanged["outcome"] != "unchanged" || count(t, f.store, "events") != audits {
		t.Fatal("equivalent permission set manufactured a change")
	}
	require(t, request(f.handler, "PUT", path, manager, "retain-identity-promote", "", `{"expected_permissions":["manage"],"permissions":["read"]}`), 409)
	require(t, request(f.handler, "PUT", "/api/v1/projects/"+two+"/credentials/"+id, manager, "not-other-project-grant", "", body), 403)
	foreign := f.grant(t, two, "synthetic-unrelated-credential", true)
	w := request(f.handler, "PUT", "/api/v1/projects/"+one+"/credentials/"+foreign, manager, "not-foreign-target", "", body)
	require(t, w, 404)
	if strings.Contains(w.Body.String(), "current_permissions") {
		t.Fatal("foreign target leaked permissions")
	}
	var globalID string
	if err := f.store.DB().QueryRow(`SELECT id FROM credentials WHERE is_admin=1`).Scan(&globalID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES(?,?,1,1)`, globalID, one); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "PUT", "/api/v1/projects/"+one+"/credentials/"+globalID, manager, "not-global-administrator-target", "", body), 404)
	for i, bad := range []string{`{}`, `{"expected_permissions":null,"permissions":["manage"]}`, `{"expected_permissions":["read","read"],"permissions":["manage"]}`, `{"expected_permissions":["read"],"permissions":["admin"]}`, `{"expected_permissions":["read"],"permissions":[]}`, `{"expected_permissions":["read"],"permissions":["write"]}`} {
		require(t, request(f.handler, "PUT", path, manager, "bad-role-"+string(rune('a'+i)), "", bad), 400)
	}
}

func TestProjectManagerPermissionEditRollbackAndReplayAuthorization(t *testing.T) {
	f := setup(t)
	p := f.project(t, "owner/one")
	manager := "synthetic-project-manager-token"
	ownerID := projectManagerGrant(t, f, p, manager)
	id := f.grant(t, p, "synthetic-managed-credential", false)
	path := "/api/v1/projects/" + p + "/credentials/" + id
	body := `{"expected_permissions":["read"],"permissions":["manage"]}`
	if _, err := f.store.DB().Exec(`CREATE TRIGGER fail_management_event BEFORE INSERT ON events WHEN NEW.event_type='credentials.permissions_changed' BEGIN SELECT RAISE(ABORT,'synthetic event failure'); END`); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "PUT", path, manager, "retry-role-after-rollback", "", body), 500)
	var write, manage int
	if err := f.store.DB().QueryRow(`SELECT can_write,can_manage FROM grants WHERE credential_id=?`, id).Scan(&write, &manage); err != nil || write != 0 || manage != 0 {
		t.Fatal("failed audit left authority changed", err)
	}
	if _, err := f.store.DB().Exec(`DROP TRIGGER fail_management_event`); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "PUT", path, manager, "retry-role-after-rollback", "", body), 200)
	req := httptest.NewRequest("PUT", path, nil)
	req.SetPathValue("project_id", p)
	req.Header.Set("Authorization", "Bearer "+manager)
	captured, err := f.store.AdminScope(req)
	if err != nil {
		t.Fatal(err)
	}
	mutation := core.Mutation{Operation: "test.management-replay", Target: id, Key: "captured-management", Request: map[string]string{"value": "same"}}
	calls := 0
	effect := func(context.Context, *sql.Tx) (any, error) {
		calls++
		return map[string]string{"outcome": "changed"}, nil
	}
	first, err := f.store.Mutate(t.Context(), captured, mutation, effect)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := f.store.Mutate(t.Context(), captured, mutation, effect)
	if err != nil || !bytes.Equal(first, replay) || calls != 1 {
		t.Fatal("authorized receipt did not replay", err, calls)
	}
	if _, err := f.store.DB().Exec(`UPDATE grants SET can_manage=0 WHERE credential_id=?`, ownerID); err != nil {
		t.Fatal(err)
	}
	require(t, request(f.handler, "PUT", path, manager, "retry-role-after-rollback", "", body), 403)
	replay, err = f.store.Mutate(t.Context(), captured, mutation, effect)
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "forbidden" || len(replay) != 0 || calls != 1 {
		t.Fatal("captured manager scope bypassed replay reauthorization", err, string(replay), calls)
	}

}

func TestCredentialLabelExplicitClearAndFreshKeyNoOp(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/labels")
	id := f.grant(t, project, "synthetic-label-subject", true)
	path := "/api/v1/projects/" + project + "/credentials/" + id + "/label"
	label := strings.Repeat("é", 40) // 80 UTF-8 bytes.
	set := `{"label":"` + label + `"}`
	clear := `{"label":""}`
	put := func(key, body string) map[string]any {
		t.Helper()
		return require(t, request(f.handler, http.MethodPut, path, f.admin, key, "", body), http.StatusOK)
	}
	var updated, actor string
	metadata := func() (string, string) {
		t.Helper()
		var stamp, owner string
		if err := f.store.DB().QueryRowContext(t.Context(), "SELECT updated_at,actor_id FROM credential_labels WHERE credential_id=?", id).Scan(&stamp, &owner); err != nil {
			t.Fatal(err)
		}
		return stamp, owner
	}
	if first := put("label-set", set); first["outcome"] != "labeled" || first["label"] != label {
		t.Fatalf("label assignment: %v", first)
	}
	updated, actor = metadata()
	if got := put("label-unchanged", set); got["outcome"] != "unchanged" || got["label"] != label {
		t.Fatalf("fresh key with equal label: %v", got)
	}
	if sameTime, sameActor := metadata(); sameTime != updated || sameActor != actor {
		t.Fatal("equal label rewrote its attribution")
	}
	if got := put("label-clear", clear); got["outcome"] != "cleared" || got["label"] != nil {
		t.Fatalf("explicit clear: %v", got)
	}
	if got := put("label-clear-again", clear); got["outcome"] != "unchanged" || got["label"] != nil {
		t.Fatalf("fresh key clear of absent label: %v", got)
	}
	if got := put("label-set", set); got["outcome"] != "labeled" || got["label"] != label {
		t.Fatalf("exact-key replay lost original receipt: %v", got)
	}
	var rows, events int
	err := f.store.DB().QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM credential_labels WHERE credential_id=?),
		(SELECT count(*) FROM events WHERE project_id=? AND event_type='credentials.labeled')`, id, project).Scan(&rows, &events)
	if err != nil || rows != 0 || events != 2 {
		t.Fatalf("expected only the real set and clear to emit events: rows=%d events=%d err=%v", rows, events, err)
	}
}

func TestProjectArchivePreservesCredentialLabelsAndWatchedBranches(t *testing.T) {
	f := setup(t)
	if err := f.store.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	one := f.project(t, "owner/one")
	two := require(t, request(f.handler, "POST", "/api/v1/projects", f.admin, "setup-watch", "", `{"name":"Watched","repository":"owner/two","watched_branches":["main","release/one"]}`), 200)["id"].(string)
	manager := "synthetic-shared-management-token"
	managerID := projectManagerGrant(t, f, one, manager)
	require(t, request(f.handler, "POST", "/api/v1/projects/"+two+"/credentials/"+managerID, f.admin, "extend-manager-test", "", `{"permissions":["manage"]}`), 200)

	shared := "synthetic-shared-access-token"
	sharedID := f.grant(t, one, shared, true)
	project := "/api/v1/projects/" + two
	require(t, request(f.handler, "POST", project+"/credentials/"+sharedID, manager, "share-writer", "", `{"permissions":["read","write"],"worker_ids":["*"]}`), 200)
	require(t, request(f.handler, "PUT", project+"/credentials/"+sharedID+"/label", shared, "writer-label", "", `{"label":"Shared"}`), 403)
	require(t, request(f.handler, "PUT", project+"/credentials/"+sharedID+"/label", manager, "manager-label", "", `{"label":"Shared"}`), 200)
	assertSharedLabel := func() {
		t.Helper()
		listed := require(t, request(f.handler, "GET", "/api/v1/projects/"+one+"/credentials", manager, "", "", ""), http.StatusOK)["items"].([]any)
		for _, item := range listed {
			row := item.(map[string]any)
			if row["id"] == sharedID && row["label"] == "Shared" && row["kind"] == "personal" {
				return
			}
		}
		t.Fatal("shared credential label was unavailable in its original project")
	}
	assertSharedLabel()
	watch := project + "/watched-branches"
	initial := require(t, request(f.handler, "GET", watch, shared, "", "", ""), 200)
	if branches := initial["branches"].([]any); initial["revision"] != float64(1) || len(branches) != 2 || branches[0] != "main" || branches[1] != "release/one" {
		t.Fatal("setup watch list not retained")
	}
	body := `{"expected_revision":1,"branches":[]}`
	require(t, request(f.handler, "PUT", watch, shared, "watch-empty", "", body), 200)
	require(t, request(f.handler, "PUT", watch, shared, "watch-empty", "", body), 200)
	require(t, request(f.handler, "PUT", watch, shared, "watch-stale", "", body), 409)
	require(t, request(f.handler, "POST", project+"/archive", manager, "archive-watch", "", `{}`), 200)
	archived := require(t, request(f.handler, "GET", project, shared, "", "", ""), 200)
	if archived["archived_at"] == "" || archived["archived_at"] == nil {
		t.Fatal("archive state not reported")
	}
	require(t, request(f.handler, "GET", watch, shared, "", "", ""), 200)
	require(t, request(f.handler, "PUT", watch, shared, "archived-write", "", `{"expected_revision":2,"branches":["develop"]}`), 409)
	require(t, request(f.handler, "POST", project+"/restore", shared, "writer-restore", "", `{}`), 403)
	require(t, request(f.handler, "POST", project+"/restore", manager, "restore-watch", "", `{}`), 200)
	assertSharedLabel()
	after := require(t, request(f.handler, "GET", watch, shared, "", "", ""), 200)
	if after["revision"] != float64(2) || len(after["branches"].([]any)) != 0 {
		t.Fatal("archive cycle changed the retained watch list")
	}
}

func TestProjectCredentialsContinueFromExactLastID(t *testing.T) {
	f := setup(t)
	if err := f.store.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	project := f.project(t, "owner/credentials-page")
	// These are list rows only, not credentials used to authenticate a request.
	if _, err := f.store.DB().ExecContext(t.Context(), `
		WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<201)
		INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked)
		SELECT printf('credential_page_%03d',i), printf('principal_page_%03d',i), printf('%064x',i),0,0 FROM n;
		INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage)
		SELECT id,?,1,0,0 FROM credentials WHERE id GLOB 'credential_page_*'`, project); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/projects/" + project + "/credentials"
	next := path
	for offset := 0; offset < 201; offset += 32 {
		page := require(t, request(f.handler, http.MethodGet, next, f.admin, "", "", ""), http.StatusOK)
		items, ok := page["items"].([]any)
		if !ok || len(items) != min(32, 201-offset) {
			t.Fatalf("wrong page length at offset %d: %d", offset, len(items))
		}
		for i, entry := range items {
			if entry.(map[string]any)["id"] != fmt.Sprintf("credential_page_%03d", offset+i+1) {
				t.Fatalf("credential at %d skipped or duplicated", offset+i)
			}
		}
		if offset+len(items) == 201 {
			if page["cursor"] != nil {
				t.Fatal("unexpected continuation on final grant")
			}
			break
		}
		cursor, ok := page["cursor"].(string)
		if !ok || cursor == "" {
			t.Fatal("missing grant continuation")
		}
		next = path + "?cursor=" + url.QueryEscape(cursor)
	}
}

func TestArchivedCredentialListKeepsCurrentManagerView(t *testing.T) {
	f := setup(t)
	if err := f.store.EnsureOAuthSchema(t.Context()); err != nil {
		t.Fatal(err)
	}
	project := f.project(t, "owner/archived-creds")
	manager := "synthetic-archive-list-manager-token"
	projectManagerGrant(t, f, project, manager)
	member := f.grant(t, project, "synthetic-archive-list-member-token", true)
	path := "/api/v1/projects/" + project
	require(t, request(f.handler, "POST", path+"/archive", manager, "archive-list", "", `{}`), 200)
	rows := require(t, request(f.handler, "GET", path+"/credentials", manager, "", "", ""), 200)["items"].([]any)
	for _, row := range rows {
		if row.(map[string]any)["id"] == member {
			return
		}
	}
	t.Fatal("current manager did not receive the retained credential roster")
}

func TestProjectKeepsItsLastPersonalManager(t *testing.T) {
	f := setup(t)
	project := f.project(t, "owner/one")
	first := projectManagerGrant(t, f, project, "synthetic-first-manager")
	base := "/api/v1/projects/" + project + "/credentials/"
	demote := `{"expected_permissions":["read","write","manage"],"permissions":["read"]}`
	refused := func(when string) {
		t.Helper()
		for _, caller := range []string{"synthetic-first-manager", f.admin} {
			for method, body := range map[string]string{"DELETE": "", "PUT": demote} {
				w := request(f.handler, method, base+first, caller, core.NewID("key"), "", body)
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "last_manager") {
					t.Fatalf("%s %s: %d %s", when, method, w.Code, w.Body.String())
				}
			}
		}
		var manage int
		if err := f.store.DB().QueryRow(`SELECT can_manage FROM grants WHERE credential_id=?`, first).Scan(&manage); err != nil || manage != 1 {
			t.Fatal("a refused change still removed manage", err)
		}
	}
	refused("only manager")

	// A connected app can end its own connection, so it cannot be the one left.
	worker := f.worker(t, project, "App")
	app := projectManagerGrant(t, f, project, "synthetic-app-manager")
	if _, err := f.store.DB().Exec(`INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES(?,?,?)`, app, project, worker); err != nil {
		t.Fatal(err)
	}
	refused("only an app beside it")

	// Removing someone who cannot manage is never refused.
	reader := f.grant(t, project, "synthetic-reader", false)
	require(t, request(f.handler, "DELETE", base+reader, "synthetic-first-manager", core.NewID("key"), "", ""), 200)

	second := projectManagerGrant(t, f, project, "synthetic-second-manager")
	require(t, request(f.handler, "PUT", base+first, "synthetic-second-manager", core.NewID("key"), "", demote), 200)
	if w := request(f.handler, "DELETE", base+second, f.admin, core.NewID("key"), "", ""); w.Code != http.StatusConflict {
		t.Fatalf("the remaining manager could be removed: %d", w.Code)
	}
}
