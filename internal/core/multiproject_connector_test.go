package core

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
)

const multiConnectorToken = "synthetic-multi-project-connector-token"

func multiConnectorExpectedPin() nativeBearerIdentity {
	return nativeBearerIdentity{
		digest: tokenHash(multiConnectorToken), credentialID: "connector", principalID: "connector-principal",
	}
}

func multiConnectorProject(index int) string { return fmt.Sprintf("project-%02d", index) }

func multiConnectorFixture(t *testing.T, projects int) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.DB().Exec(`INSERT INTO credentials VALUES('connector','connector-principal',?,0,0)`, tokenHash(multiConnectorToken)); err != nil {
		t.Fatal(err)
	}
	for i := range projects {
		project := multiConnectorProject(i)
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT INTO projects VALUES(?,?,?,?)`, []any{project, project, i + 1, "synthetic/" + project}},
			{`INSERT INTO project_handles VALUES(?,?)`, []any{project, project}},
			{`INSERT INTO workers VALUES(?,'worker','Worker'),(?,'other-worker','Other worker')`, []any{project, project}},
			{`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) VALUES('connector',?,1,1,1)`, []any{project}},
		} {
			if _, err := s.DB().Exec(statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s, dir
}

func multiConnectorBind(t *testing.T, s *Store, projects ...int) {
	t.Helper()
	tx, err := s.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, project := range projects {
		if err := BindConnectorCredential(t.Context(), tx, "connector", multiConnectorProject(project), "worker"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func multiConnectorRequest(s *Store, project, worker string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "http://synthetic.test/", nil)
	r.SetPathValue("project_id", project)
	r.Header.Set("Authorization", "Bearer "+multiConnectorToken)
	r.Header.Set("X-FC-Worker", worker)
	r.Header.Set("X-FC-Instance", s.InstanceID())
	return r
}

func multiConnectorAccess(t *testing.T, s *Store) ConnectorAccess {
	t.Helper()
	access, token, err := s.AuthenticateConnector(multiConnectorRequest(s, "", ""))
	if err != nil || token != multiConnectorToken {
		t.Fatalf("connector authentication: %v", err)
	}
	return access
}

func multiConnectorExec(t *testing.T, s *Store, statement string, args ...any) {
	t.Helper()
	if _, err := s.DB().Exec(statement, args...); err != nil {
		t.Fatal(err)
	}
}

func TestConnectorReauthorizationSoleAndExplicitWorkersPositive(t *testing.T) {
	ctx := t.Context()
	s, _ := multiConnectorFixture(t, 1)
	multiConnectorBind(t, s, 0)
	only := multiConnectorAccess(t, s).Bindings[0]
	if err := s.ReauthorizeConnector(ctx, multiConnectorToken, only.RequireSoleWorker()); err != nil {
		t.Fatalf("current sole nominated worker: %v", err)
	}
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := BindConnectorCredential(ctx, tx, "connector", only.ProjectID, "other-worker"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	multiple := multiConnectorAccess(t, s).Bindings[0]
	wantWorkers := []string{"other-worker", "worker"}
	if !reflect.DeepEqual(multiple.Workers, wantWorkers) {
		t.Fatalf("current worker roster = %v, want %v", multiple.Workers, wantWorkers)
	}
	for _, worker := range wantWorkers {
		explicit := multiple
		explicit.WorkerID = worker
		// An explicit choice uses the current binding, not the earlier
		// discovery snapshot that only listed the first worker.
		explicit.Workers = only.Workers
		if err := s.ReauthorizeConnector(ctx, multiConnectorToken, explicit); err != nil {
			t.Fatalf("current explicitly named worker %q: %v", worker, err)
		}
	}
}

func TestMultiProjectConnectorBindingsBoundedImmutableAndActive(t *testing.T) {
	s, _ := multiConnectorFixture(t, 18)
	if MaxConnectorProjects != 16 {
		t.Fatal("connector project limit changed")
	}
	multiConnectorBind(t, s, 15)
	// SQLite REPLACE can bypass delete triggers: the insert guard must reject
	// rebinding the same project before the overall project cap is reached.
	if _, err := s.DB().Exec(`INSERT OR REPLACE INTO connector_credentials VALUES('connector','project-15','worker')`); err == nil {
		t.Fatal("replacement bypassed immutable project/worker binding")
	}
	// Reverse insertion order must not affect deterministic discovery order.
	multiConnectorExec(t, s, `INSERT INTO connector_credentials VALUES('connector','project-14','other-worker')`)
	for i := 13; i >= 0; i-- {
		multiConnectorBind(t, s, i)
	}
	access := multiConnectorAccess(t, s)
	if !access.MultiProject || access.MultiWorker || len(access.Bindings) != 16 {
		t.Fatal("bounded multi-project roster has the wrong mode or size")
	}
	pin := multiConnectorExpectedPin()
	if access.ExpectedIdentity() != s.connectorIdentity(pin) {
		t.Fatal("bounded multi-project roster did not pin the original static credential")
	}
	for i, binding := range access.Bindings {
		worker := "worker"
		if i == 14 {
			worker = "other-worker"
		}
		if !reflect.DeepEqual(binding, ConnectorBinding{ProjectID: multiConnectorProject(i), WorkerID: worker, Workers: []string{worker}, write: true, manage: true, identity: pin}) {
			t.Fatalf("discovery order, permission or identity snapshot changed at index %d", i)
		}
	}
	for _, statement := range []string{
		`UPDATE connector_credentials SET worker_id='other-worker' WHERE project_id='project-00'`,
		`UPDATE connector_credentials SET project_id='project-16' WHERE project_id='project-00'`,
		`INSERT INTO connector_credentials VALUES('connector','project-00','worker')`,
		`INSERT INTO connector_credentials VALUES('connector','project-16','worker')`,
	} {
		if _, err := s.DB().Exec(statement); err == nil {
			t.Fatalf("immutable binding or project cap bypassed: %s", statement)
		}
	}
	// Revoking a grant neither releases the cap nor removes connector identity.
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	if _, err := s.DB().Exec(`INSERT INTO connector_credentials VALUES('connector','project-16','worker')`); err == nil {
		t.Fatal("grant revocation released an immutable binding slot")
	}
	access = multiConnectorAccess(t, s)
	if !access.MultiProject || len(access.Bindings) != 15 || access.Bindings[0].ProjectID != "project-01" {
		t.Fatalf("revocation affected other projects: %+v", access)
	}

	for _, kind := range []string{"admin", "revoked", "ordinary"} {
		admin, revoked := kind == "admin", kind == "revoked"
		multiConnectorExec(t, s, `INSERT INTO credentials VALUES(?,?,?,?,?)`, kind, kind+"-principal", tokenHash("synthetic-"+kind), admin, revoked)
		multiConnectorExec(t, s, `INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES(?,'project-17',1,1)`, kind)
		if kind != "ordinary" {
			if _, err := s.DB().Exec(`INSERT INTO connector_credentials VALUES(?,'project-17','worker')`, kind); err == nil {
				t.Fatalf("%s credential received a connector binding", kind)
			}
		}
	}
	for _, statement := range []string{
		`INSERT INTO connector_credentials VALUES('ordinary','project-00','worker')`, // No grant.
		`INSERT INTO connector_credentials VALUES('ordinary','project-17','missing-worker')`,
	} {
		if _, err := s.DB().Exec(statement); err == nil {
			t.Fatalf("binding checks or foreign keys bypassed: %s", statement)
		}
	}
	// The same eligible project and worker can take a second credential's
	// first binding while the original credential remains at its own cap.
	multiConnectorExec(t, s, `INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('ordinary','project-16',1,1)`)
	multiConnectorExec(t, s, `INSERT INTO connector_credentials VALUES('ordinary','project-16','worker')`)
	if _, err := s.DB().Exec(`INSERT INTO connector_credentials VALUES('connector','project-16','worker')`); err == nil {
		t.Fatal("another credential's binding changed the original credential's cap")
	}
	// Satisfy all foreign keys so a missing CHECK cannot masquerade as
	// enforcement by an unrelated binding constraint.
	multiConnectorExec(t, s, `INSERT INTO projects VALUES('','Empty project fixture',9001,'synthetic/empty-project')`)
	multiConnectorExec(t, s, `INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('ordinary','',1,1)`)
	multiConnectorExec(t, s, `INSERT INTO workers VALUES('','worker','Fixture parent'),('project-17','','Fixture empty worker')`)
	for _, statement := range []string{
		`INSERT INTO connector_credentials VALUES('ordinary','','worker')`,
		`INSERT INTO connector_credentials VALUES('ordinary','project-17','')`,
	} {
		_, err := s.DB().Exec(statement)
		var sqlite interface{ Code() int }
		if !errors.As(err, &sqlite) || sqlite.Code() != 275 { // SQLITE_CONSTRAINT_CHECK
			t.Fatalf("nonempty binding check was not the refusing constraint: %v", err)
		}
	}
	// The public transaction helper still enforces worker activity for issuance.
	multiConnectorExec(t, s, `INSERT INTO worker_retirements VALUES('project-17','worker','2026-11-01T00:00:00Z','synthetic-actor')`)
	tx, err := s.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	err = BindConnectorCredential(t.Context(), tx, "ordinary", "project-17", "worker")
	_ = tx.Rollback()
	receiptCode(t, err, "worker_retired")
	if got := receiptRows(t, s.DB(), `PRAGMA foreign_key_check`); len(got) != 0 {
		t.Fatal("connector schema has invalid foreign keys", got)
	}
}

func TestConnectorWorkerRosterPreservesPerProjectLimitsAndScope(t *testing.T) {
	s, _ := multiConnectorFixture(t, 2)
	multiConnectorBind(t, s, 0, 1)
	for projectIndex, extras := range []int{8, 7} {
		project := multiConnectorProject(projectIndex)
		for i := 0; i < extras; i++ {
			worker := fmt.Sprintf("worker-extra-%02d", i)
			multiConnectorExec(t, s, `INSERT INTO workers VALUES(?,?,?)`, project, worker, worker)
			multiConnectorExec(t, s, `INSERT INTO connector_credentials VALUES('connector',?,?)`, project, worker)
		}
	}
	access := multiConnectorAccess(t, s)
	if !access.MultiProject || !access.MultiWorker || len(access.Bindings) != 2 {
		t.Fatalf("two-project worker roster mismatch: %+v", access)
	}
	for i, count := range []int{9, 8} {
		binding := access.Bindings[i]
		want := []string{"worker"}
		for n := 0; n < count-1; n++ {
			want = append(want, fmt.Sprintf("worker-extra-%02d", n))
		}
		if binding.ProjectID != multiConnectorProject(i) || binding.WorkerID != "" || !reflect.DeepEqual(binding.Workers, want) {
			t.Fatalf("worker roster was truncated or defaulted: %+v", binding)
		}
		_, err := s.Scope(multiConnectorRequest(s, binding.ProjectID, ""), "write")
		receiptCode(t, err, "forbidden")
		if scope, err := s.Scope(multiConnectorRequest(s, binding.ProjectID, want[len(want)-1]), "write"); err != nil || scope.WorkerID != want[len(want)-1] {
			t.Fatalf("selected authorized worker failed: %+v %v", scope, err)
		}
	}
	_, err := s.Scope(multiConnectorRequest(s, "project-01", "worker-extra-07"), "write")
	receiptCode(t, err, "forbidden")
	for i := 8; i < 16; i++ {
		worker := fmt.Sprintf("worker-extra-%02d", i)
		multiConnectorExec(t, s, `INSERT INTO workers VALUES('project-00',?,?)`, worker, worker)
		_, err := s.DB().Exec(`INSERT INTO connector_credentials VALUES('connector','project-00',?)`, worker)
		if (err == nil) != (i < 15) {
			t.Fatalf("per-project worker limit incorrectly handled worker %d: %v", i, err)
		}
	}
	// Filling one project does not consume the other project's capacity.
	const otherWorker = "worker-extra-07"
	multiConnectorExec(t, s, `INSERT INTO workers VALUES('project-01',?,?)`, otherWorker, otherWorker)
	multiConnectorExec(t, s, `INSERT INTO connector_credentials VALUES('connector','project-01',?)`, otherWorker)
	if roster := multiConnectorAccess(t, s).Bindings; len(roster) != 2 ||
		len(roster[0].Workers) != MaxConnectorWorkers || len(roster[1].Workers) != 9 ||
		roster[1].Workers[8] != otherWorker {
		t.Fatalf("another project's worker capacity changed after the first filled: %+v", roster)
	}

}

func TestWildcardConnectorExactWorkerBeyondDiscoveryLimit(t *testing.T) {
	s, _ := multiConnectorFixture(t, 1)
	project := multiConnectorProject(0)
	tx, err := s.writer.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := range maxActingWorkers - 1 {
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO workers VALUES(?,?,?)`, project, fmt.Sprintf("a-worker-%03d", i), fmt.Sprintf("Worker %03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := BindConnectorCredential(t.Context(), tx, "connector", project, AllWorkers); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	access := multiConnectorAccess(t, s)
	if len(access.Bindings) != 1 || !access.MultiWorker {
		t.Fatal("expected one multi-worker project")
	}
	binding := access.Bindings[0]
	if len(binding.Workers) != maxActingWorkers || !binding.AllowsUnlistedWorkerSelection() || binding.Workers[maxActingWorkers-1] != "other-worker" {
		t.Fatal("wildcard discovery did not truthfully describe its bounded prefix")
	}
	first, err := s.ConnectorWildcardWorkers(t.Context(), multiConnectorToken, binding, "")
	if err != nil || first.NextCursor == "" || !reflect.DeepEqual(first.IDs, binding.Workers) {
		t.Fatal("first discovery page did not match admitted prefix", err)
	}
	tail, err := s.ConnectorWildcardWorkers(t.Context(), multiConnectorToken, binding, first.NextCursor)
	if err != nil || tail.NextCursor != "" || !reflect.DeepEqual(tail.IDs, []string{"worker"}) {
		t.Fatal("continuation did not return the ordinary singleton tail", err)
	}
	binding.WorkerID = "worker"
	if err := s.ReauthorizeConnector(t.Context(), multiConnectorToken, binding); err != nil {
		t.Fatal("ordinary exact worker behind the discovery prefix was not authorized", err)
	}
}

func TestMultiProjectConnectorModeUsesHistoricalBindings(t *testing.T) {
	s, _ := multiConnectorFixture(t, 4)
	multiConnectorBind(t, s, 2)
	if access := multiConnectorAccess(t, s); access.MultiProject || len(access.Bindings) != 1 || access.Bindings[0].ProjectID != "project-02" {
		t.Fatalf("single binding lost legacy mode: %+v", access)
	}
	multiConnectorBind(t, s, 3, 1, 0)
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	multiConnectorExec(t, s, `INSERT INTO worker_retirements VALUES('project-01','worker','2026-11-01T00:00:00Z','synthetic-actor')`)
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-03'`)
	access := multiConnectorAccess(t, s)
	pin := multiConnectorExpectedPin()
	want := ConnectorAccess{MultiProject: true, expectedIdentity: s.connectorIdentity(pin), Bindings: []ConnectorBinding{
		{ProjectID: "project-02", WorkerID: "worker", Workers: []string{"worker"}, write: true, manage: true, identity: pin},
		{ProjectID: "project-03", WorkerID: "worker", Workers: []string{"worker"}, identity: pin},
	}}
	if !reflect.DeepEqual(access, want) {
		t.Fatal("inactive bindings, permission changes or native identity pin not isolated")
	}
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0 WHERE credential_id='connector' AND project_id='project-03'`)
	if access := multiConnectorAccess(t, s); !access.MultiProject || len(access.Bindings) != 1 || access.Bindings[0].ProjectID != "project-02" {
		t.Fatalf("one survivor incorrectly reverted to legacy mode: %+v", access)
	}
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-02'`)
	access, token, err := s.AuthenticateConnector(multiConnectorRequest(s, "", ""))
	receiptCode(t, err, "unauthorized")
	if len(access.Bindings) != 0 || access.MultiProject || token != "" {
		t.Fatal("unusable connector returned access or a token")
	}
	// Authentication still recognizes a connector, even with no active grant.
	identity, err := s.Authenticate(multiConnectorRequest(s, "", ""))
	if err != nil || !identity.connector {
		t.Fatal("connector identity depended on current grants", err)
	}
}

func TestMultiProjectConnectorNativeScopeAndBrowserIsolation(t *testing.T) {
	s, _ := multiConnectorFixture(t, 4)
	multiConnectorBind(t, s, 2, 0)
	multiConnectorExec(t, s, `INSERT INTO connector_credentials VALUES('connector','project-01','other-worker')`)
	multiConnectorExec(t, s, `UPDATE grants SET can_manage=0 WHERE credential_id='connector' AND project_id='project-01'`)
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-02'`)
	for _, tc := range []struct {
		project, worker, permission, code string
	}{
		{"project-00", "worker", "read", ""},
		{"project-00", "worker", "write", ""},
		{"project-00", "worker", "admin", ""},
		{"project-01", "other-worker", "write", ""},
		{"project-01", "other-worker", "admin", "forbidden"},
		{"project-01", "worker", "read", "forbidden"},
		{"project-02", "worker", "read", ""},
		{"project-02", "worker", "write", "forbidden"},
		{"project-02", "worker", "admin", "forbidden"},
		{"project-00", "other-worker", "read", "forbidden"},
		{"project-01", "", "read", "forbidden"},
		{"project-03", "worker", "read", "forbidden"}, // Grant exists, but no binding.
		{"project-03", "worker", "admin", "forbidden"},
		{"", "", "admin", "forbidden"},
	} {
		t.Run(tc.project+"/"+tc.worker+"/"+tc.permission, func(t *testing.T) {
			r := multiConnectorRequest(s, tc.project, tc.worker)
			var scope Scope
			var err error
			if tc.permission == "admin" {
				scope, err = s.AdminScope(r)
			} else {
				scope, err = s.Scope(r, tc.permission)
			}
			if tc.code != "" {
				receiptCode(t, err, tc.code)
				return
			}
			if err != nil || scope.ProjectID != tc.project || scope.WorkerID != tc.worker || !scope.connector {
				t.Fatal("selected connector scope changed", err)
			}
			if err := s.Read(t.Context(), scope, func(context.Context, *sql.Tx) error { return nil }); err != nil {
				t.Fatal("valid scope failed transaction reauthorization", err)
			}
			forged := scope
			forged.WorkerID = "other-worker"
			if forged.WorkerID == scope.WorkerID {
				forged.WorkerID = "worker"
			}
			for _, attributed := range []bool{scope.connector, false} {
				// The worker must be checked both with the original cached
				// attribution and with it absent.
				forged.connector = attributed
				called := false
				err = s.Read(t.Context(), forged, func(context.Context, *sql.Tx) error { called = true; return nil })
				receiptCode(t, err, "forbidden")
				if called {
					t.Fatalf("mismatched worker invoked read callback (cached attribution=%t)", attributed)
				}
			}
			forged = scope
			forged.ProjectID = "project-03"
			err = s.Read(t.Context(), forged, func(context.Context, *sql.Tx) error { t.Fatal("unbound project invoked read callback"); return nil })
			receiptCode(t, err, "forbidden")
		})
	}
	const ordinaryToken = "synthetic-browser-eligible-token"
	multiConnectorExec(t, s, `INSERT INTO credentials VALUES('browser-eligible','ordinary-principal',?,0,0)`, tokenHash(ordinaryToken))
	multiConnectorExec(t, s, `INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('browser-eligible','project-00',1,1)`)
	const browserID = "0123456789abcdef0123456789abcdef"
	control := multiConnectorRequest(s, "project-00", "worker")
	control.Header.Set("Authorization", "Bearer "+ordinaryToken)
	if _, cookie, err := s.CreateBrowserSession(control, browserID); err != nil || cookie == nil {
		t.Fatalf("ordinary credential did not receive a browser session: %v", err)
	}
	for i := range 4 {
		worker := "worker"
		if i == 1 {
			worker = "other-worker"
		}
		r := multiConnectorRequest(s, multiConnectorProject(i), worker)
		_, cookie, err := s.CreateBrowserSession(r, browserID)
		receiptCode(t, err, "forbidden")
		if cookie != nil {
			t.Fatal("connector received a browser cookie")
		}
	}
	// Revoking one project cannot turn the same credential into an unbound
	// native principal on an unbound grant in a different project.
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	_, err := s.Scope(multiConnectorRequest(s, "project-03", "other-worker"), "read")
	receiptCode(t, err, "forbidden")
	if _, err := s.Scope(multiConnectorRequest(s, "project-01", "other-worker"), "write"); err != nil {
		t.Fatal("another project's revocation removed valid native access", err)
	}
}

func TestMultiProjectConnectorNativeMutationAfterUnrelatedGrantDowngrade(t *testing.T) {
	s, _ := multiConnectorFixture(t, 2)
	multiConnectorBind(t, s, 0, 1)
	scope, err := s.Scope(multiConnectorRequest(s, "project-01", "worker"), "write")
	if err != nil {
		t.Fatal("acquire native write scope:", err)
	}
	mutation := Mutation{
		Operation: "test.native-connector-write",
		Target:    "project-01",
		Key:       "unaffected-native-write",
		Request:   struct{}{},
	}
	receipt, err := s.Mutate(t.Context(), scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES('test:unaffected-native-write','committed')`)
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal("authorized native mutation failed:", err)
	}
	var marker string
	if err := s.DB().QueryRowContext(t.Context(), `SELECT value FROM metadata WHERE key='test:unaffected-native-write'`).Scan(&marker); err != nil || marker != "committed" {
		t.Fatalf("native mutation did not commit a durable marker: %q, %v", marker, err)
	}
	noReplayCallback := func(context.Context, *sql.Tx) (any, error) {
		t.Fatal("exact receipt replay invoked the mutation callback")
		return nil, nil
	}
	// Downgrading the unrelated project must not affect fresh writes or
	// recovery of a committed receipt in the already authorized project.
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	fresh := mutation
	fresh.Key = "fresh-after-unrelated-downgrade"
	const freshMarkerKey = "test:fresh-native-write-after-unrelated-downgrade"
	if _, err := s.Mutate(t.Context(), scope, fresh, func(ctx context.Context, tx *sql.Tx) (any, error) {
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?)`, freshMarkerKey, "committed")
		return struct{}{}, err
	}); err != nil {
		t.Fatal("unrelated downgrade blocked a fresh mutation:", err)
	}
	marker = ""
	if err := s.DB().QueryRowContext(t.Context(), `SELECT value FROM metadata WHERE key=?`, freshMarkerKey).Scan(&marker); err != nil || marker != "committed" {
		t.Fatalf("fresh native mutation did not commit after unrelated downgrade: %q, %v", marker, err)
	}
	if replay, found, err := s.Replay(t.Context(), scope, mutation); err != nil || !found || !bytes.Equal(replay, receipt) {
		t.Fatalf("unrelated downgrade changed exact replay: found=%t, err=%v", found, err)
	}
	if replay, err := s.Mutate(t.Context(), scope, mutation, noReplayCallback); err != nil || !bytes.Equal(replay, receipt) {
		t.Fatalf("unrelated downgrade changed exact mutation replay: %v", err)
	}
	// The selected project must use its own grant even while another
	// project remains writable through this connector.
	multiConnectorExec(t, s, `UPDATE grants SET can_write=1,can_manage=1 WHERE credential_id='connector' AND project_id='project-00'`)
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-01'`)
	if _, err := s.Scope(multiConnectorRequest(s, "project-00", "worker"), "write"); err != nil {
		t.Fatal("unrelated project is not writable during selected downgrade:", err)
	}
	if _, err := s.Scope(multiConnectorRequest(s, "project-01", "worker"), "read"); err != nil {
		t.Fatal("write downgrade unexpectedly removed read access:", err)
	}
	if replay, found, err := s.Replay(t.Context(), scope, mutation); found || len(replay) != 0 {
		t.Fatal("selected downgrade disclosed the committed write receipt")
	} else {
		receiptCode(t, err, "forbidden")
	}
	if replay, err := s.Mutate(t.Context(), scope, mutation, noReplayCallback); len(replay) != 0 {
		t.Fatal("selected downgrade disclosed the committed receipt through mutation")
	} else {
		receiptCode(t, err, "forbidden")
	}
	called := false
	_, err = s.Mutate(t.Context(), scope, Mutation{
		Operation: "test.native-connector-write",
		Target:    "project-01",
		Key:       "selected-project-now-read-only",
		Request:   struct{}{},
	}, func(context.Context, *sql.Tx) (any, error) {
		called = true
		return struct{}{}, nil
	})
	receiptCode(t, err, "forbidden")
	if called {
		t.Fatal("mutation callback ran after selected project became read-only")
	}
}

func TestMultiProjectConnectorReauthorizationIsSelectedAndPermissionPinned(t *testing.T) {
	for _, tc := range []struct {
		name, change       string
		initiallyWriteOnly bool
	}{
		{"read revoked", `UPDATE grants SET can_read=0,can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`, false},
		{"write removed", `UPDATE grants SET can_write=0 WHERE credential_id='connector' AND project_id='project-00'`, true},
		{"management removed", `UPDATE grants SET can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`, false},
		{"worker retired", `INSERT INTO worker_retirements VALUES('project-00','worker','2026-11-01T00:00:00Z','synthetic-actor')`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := multiConnectorFixture(t, 2)
			multiConnectorBind(t, s, 1, 0)
			if tc.initiallyWriteOnly {
				multiConnectorExec(t, s, `UPDATE grants SET can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
			}
			original := multiConnectorAccess(t, s)
			if len(original.Bindings) != 2 || original.Bindings[0].ProjectID != "project-00" || original.Bindings[1].ProjectID != "project-01" {
				t.Fatalf("expected both ordered project bindings, got %+v", original.Bindings)
			}
			if tc.initiallyWriteOnly {
				binding := original.Bindings[0]
				if binding.ProjectID != "project-00" || !binding.write || binding.manage {
					t.Fatal("write revocation fixture must capture precisely read/write authority")
				}
			}
			multiConnectorExec(t, s, tc.change)
			receiptCode(t, s.ReauthorizeConnector(t.Context(), multiConnectorToken, original.Bindings[0]), "unauthorized")
			if err := s.ReauthorizeConnector(t.Context(), multiConnectorToken, original.Bindings[1]); err != nil {
				t.Fatal("unrelated project change invalidated selected response", err)
			}
			current := multiConnectorAccess(t, s)
			if !current.MultiProject {
				t.Fatal("remaining project lost its multi-project identity")
			}
			var found bool
			for _, binding := range current.Bindings {
				found = found || reflect.DeepEqual(binding, original.Bindings[1])
			}
			if !found {
				t.Fatalf("rediscovery lost the unaffected binding: %+v", current.Bindings)
			}
			forged := original.Bindings[1]
			forged.WorkerID = "other-worker"
			receiptCode(t, s.ReauthorizeConnector(t.Context(), multiConnectorToken, forged), "unauthorized")
			multiConnectorExec(t, s, `UPDATE credentials SET revoked=1 WHERE id='connector'`)
			receiptCode(t, s.ReauthorizeConnector(t.Context(), multiConnectorToken, original.Bindings[1]), "unauthorized")
			_, _, err := s.AuthenticateConnector(multiConnectorRequest(s, "", ""))
			receiptCode(t, err, "unauthorized")
		})
	}
	// A read-only snapshot can remain usable when a later write upgrade is
	// removed again; reauthorization pins original permissions, not later ones.
	s, _ := multiConnectorFixture(t, 2)
	multiConnectorBind(t, s, 0, 1)
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	readOnly := multiConnectorAccess(t, s).Bindings[0]
	multiConnectorExec(t, s, `UPDATE grants SET can_write=1 WHERE credential_id='connector' AND project_id='project-00'`)
	if err := s.ReauthorizeConnector(t.Context(), multiConnectorToken, readOnly); err != nil {
		t.Fatal("permission upgrade invalidated a read-only result", err)
	}
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0 WHERE credential_id='connector' AND project_id='project-00'`)
	if err := s.ReauthorizeConnector(t.Context(), multiConnectorToken, readOnly); err != nil {
		t.Fatal("original read-only permission snapshot was not retained", err)
	}
	multiConnectorExec(t, s, `UPDATE grants SET can_read=0 WHERE credential_id='connector' AND project_id='project-00'`)
	receiptCode(t, s.ReauthorizeConnector(t.Context(), multiConnectorToken, readOnly), "unauthorized")
}

func TestMultiProjectConnectorManagementReplayAndRetainedAdministrator(t *testing.T) {
	s, _ := multiConnectorFixture(t, 3)
	multiConnectorBind(t, s, 1, 0)
	var scopes []Scope
	checkReceiptProject := func(raw json.RawMessage, project string) {
		t.Helper()
		var fields map[string]string
		if err := json.Unmarshal(raw, &fields); err != nil || fields["project_id"] != project {
			t.Fatalf("receipt project = %q, want %q (decode: %v)", fields["project_id"], project, err)
		}
	}
	mutation := Mutation{Operation: "test.connector.manage", Target: "settings", Key: "original-key", Request: "original"}
	for i := range 2 {
		scope, err := s.AdminScope(multiConnectorRequest(s, multiConnectorProject(i), "worker"))
		if err != nil {
			t.Fatal(err)
		}
		scopes = append(scopes, scope)
		receipt, err := s.Mutate(t.Context(), scope, mutation, func(context.Context, *sql.Tx) (any, error) {
			return map[string]string{"project_id": scope.ProjectID}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		checkReceiptProject(receipt, multiConnectorProject(i))
	}
	checkRetained := func(project, worker, code string) {
		t.Helper()
		tx, err := s.writer.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckProjectAdministrator(t.Context(), tx, project, "connector-principal", worker)
		_ = tx.Rollback()
		if code == "" {
			if err != nil {
				t.Fatal("retained selected project manager was rejected", err)
			}
		} else {
			receiptCode(t, err, code)
		}
	}
	checkRetained("project-00", "worker", "")
	checkRetained("project-01", "worker", "")
	checkRetained("project-01", "other-worker", "forbidden")
	checkRetained("project-02", "worker", "forbidden")
	multiConnectorExec(t, s, `UPDATE grants SET can_manage=0 WHERE credential_id='connector' AND project_id='project-00'`)
	checkRetained("project-00", "worker", "forbidden")
	checkRetained("project-01", "worker", "")
	err := s.Read(t.Context(), scopes[0], func(context.Context, *sql.Tx) error {
		t.Fatal("downgraded management read invoked callback")
		return nil
	})
	receiptCode(t, err, "forbidden")
	deniedReplay, found, err := s.Replay(t.Context(), scopes[0], mutation)
	receiptCode(t, err, "forbidden")
	if found || len(deniedReplay) != 0 {
		t.Fatalf("downgraded management replay returned receipt: found=%v bytes=%d", found, len(deniedReplay))
	}
	deniedMutation, err := s.Mutate(t.Context(), scopes[0], mutation, func(context.Context, *sql.Tx) (any, error) {
		t.Fatal("downgraded replay invoked mutation")
		return nil, nil
	})
	receiptCode(t, err, "forbidden")
	if len(deniedMutation) != 0 {
		t.Fatalf("downgraded management mutation returned %d receipt bytes", len(deniedMutation))
	}
	replayed, found, err := s.Replay(t.Context(), scopes[1], mutation)
	if err != nil || !found {
		t.Fatal("another project's downgrade invalidated management replay", err)
	}
	checkReceiptProject(replayed, "project-01")
	multiConnectorExec(t, s, `INSERT INTO worker_retirements VALUES('project-01','worker','2026-11-01T00:00:00Z','synthetic-actor')`)
	checkRetained("project-01", "worker", "forbidden")
	err = s.Read(t.Context(), scopes[1], func(context.Context, *sql.Tx) error { t.Fatal("retired manager invoked callback"); return nil })
	receiptCode(t, err, "unauthorized")
	deniedReplay, found, err = s.Replay(t.Context(), scopes[1], mutation)
	receiptCode(t, err, "unauthorized")
	if found || len(deniedReplay) != 0 {
		t.Fatalf("retired manager replay returned receipt: found=%v bytes=%d", found, len(deniedReplay))
	}
	deniedMutation, err = s.Mutate(t.Context(), scopes[1], mutation, func(context.Context, *sql.Tx) (any, error) {
		t.Fatal("retired manager replay invoked mutation")
		return nil, nil
	})
	receiptCode(t, err, "unauthorized")
	if len(deniedMutation) != 0 {
		t.Fatalf("retired manager mutation returned %d receipt bytes", len(deniedMutation))
	}
}

func TestMultiProjectConnectorRetainedAdministratorAfterCredentialRevocation(t *testing.T) {
	s, _ := multiConnectorFixture(t, 2)
	multiConnectorBind(t, s, 0, 1)
	checkManager := func() error {
		t.Helper()
		tx, err := s.writer.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return CheckProjectAdministrator(t.Context(), tx, "project-01", "connector-principal", "worker")
	}
	if err := checkManager(); err != nil {
		t.Fatal("active selected project manager was rejected", err)
	}
	// Keep the same active worker, binding and full grant; revoke only its credential.
	multiConnectorExec(t, s, `UPDATE credentials SET revoked=1 WHERE id='connector'`)
	receiptCode(t, checkManager(), "forbidden")
}

func TestMultiProjectConnectorRejectsNonConnectorAndMalformedBearers(t *testing.T) {
	s, _ := multiConnectorFixture(t, 1)
	multiConnectorBind(t, s, 0)
	multiConnectorExec(t, s, `INSERT INTO credentials VALUES('ordinary','ordinary-principal',?,0,0),('admin','admin-principal',?,1,0)`, tokenHash("synthetic-ordinary-token"), tokenHash("synthetic-admin-token"))
	multiConnectorExec(t, s, `INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('ordinary','project-00',1,1)`)
	// Model an opaque hash from a retained store. If the connector accidentally
	// skips its grammar check, the malformed presentation is not rejected merely
	// because its hash has no corresponding usable binding.
	commaToken := multiConnectorToken + ","
	multiConnectorExec(t, s, `INSERT INTO credentials VALUES('comma','comma-principal',?,0,0)`, tokenHash(commaToken))
	multiConnectorExec(t, s, `INSERT INTO grants(credential_id,project_id,can_read,can_write) VALUES('comma','project-00',1,1)`)
	multiConnectorExec(t, s, `INSERT INTO connector_credentials(credential_id,project_id,worker_id) VALUES('comma','project-00','worker')`)

	bearer := "Bearer " + multiConnectorToken
	// Verify the parser itself so the absence of a credential with this
	// opaque token cannot hide a framing regression.
	for _, malformed := range []string{bearer + " ", "Bearer \t" + multiConnectorToken} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header.Set("Authorization", malformed)
		token, err := bearerToken(r)
		receiptCode(t, err, "unauthorized")
		if token != "" {
			t.Fatal("malformed bearer framing yielded a token")
		}
	}
	for _, tc := range []struct {
		name    string
		headers []string
	}{
		{"missing header", nil},
		{"unknown credential", []string{"Bearer missing-token"}},
		{"empty credential", []string{"Bearer"}},
		{"wrong scheme", []string{"Basic " + multiConnectorToken}},
		{"duplicate Authorization fields", []string{bearer, bearer}},
		{"comma in retained credential", []string{"Bearer " + commaToken}},
		{"trailing space", []string{bearer + " "}},
		{"empty after separator", []string{"Bearer   "}},
		{"tab after space", []string{"Bearer \t" + multiConnectorToken}},
		{"ordinary credential", []string{"Bearer synthetic-ordinary-token"}},
		{"administrator credential", []string{"Bearer synthetic-admin-token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			for _, header := range tc.headers {
				r.Header.Add("Authorization", header)
			}
			access, token, err := s.AuthenticateConnector(r)
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != "unauthorized" || failure.Status != http.StatusUnauthorized ||
				!failure.bearerChallenge || token != "" || len(access.Bindings) != 0 {
				t.Fatal("invalid connector did not fail closed with a bearer challenge")
			}
		})
	}
	for _, prefix := range []string{"Bearer ", "bearer ", "bEaReR ", "Bearer   "} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", nil)
		r.Header.Set("Authorization", prefix+multiConnectorToken)
		access, token, err := s.AuthenticateConnector(r)
		if err != nil || token != multiConnectorToken || len(access.Bindings) != 1 || access.Bindings[0].ProjectID != "project-00" {
			t.Fatalf("%s did not retain ordinary connector authentication: %v", prefix, err)
		}
	}

	// Native ordinary and instance-administrator behavior remains unchanged.
	r := multiConnectorRequest(s, "project-00", "other-worker")
	r.Header.Set("Authorization", "Bearer synthetic-ordinary-token")
	if _, err := s.Scope(r, "write"); err != nil {
		t.Fatal("ordinary credential became worker-bound", err)
	}
	r.Header.Set("Authorization", "Bearer synthetic-admin-token")
	r.SetPathValue("project_id", "")
	r.Header.Del("X-FC-Worker")
	if _, err := s.AdminScope(r); err != nil {
		t.Fatal("instance administrator lost native access", err)
	}
}

// Replace the current worker table with the predecessor physical layout before
// an upgrade fixture is reopened. Keep references to the original table name.
