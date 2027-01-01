package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func historyCollectionDaemonSource(t *testing.T) activationCommandFixture {
	t.Helper()
	f := activationCommandFixture{dir: filepath.Join(t.TempDir(), "private")}
	store, err := core.Open(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := presentation.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(filepath.Join(f.dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	f.token, f.instance = strings.TrimSpace(string(token)), store.InstanceID()
	mux := server.New(store, server.WithRepositoryResolver(func(context.Context, string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 123, FullName: "synthetic/history-daemon"}, nil
	}))
	for _, route := range []struct {
		path, body string
		target     *string
	}{
		{"/api/v1/projects", `{"name":"Synthetic history daemon","repository":"synthetic/history-daemon"}`, &f.project},
		{"", `{"name":"collector"}`, &f.worker},
	} {
		path := route.path
		if path == "" {
			path = "/api/v1/projects/" + f.project + "/workers"
		}
		r := httptest.NewRequest("POST", path, strings.NewReader(route.body))
		r.Header.Set("Authorization", "Bearer "+f.token)
		r.Header.Set("X-FC-Instance", store.InstanceID())
		r.Header.Set("Idempotency-Key", core.NewID("fixture"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var response struct {
			ID string `json:"id"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response.ID == "" {
			t.Fatal("offline daemon seed failed", w.Code)
		}
		*route.target = response.ID
	}
	return f
}

// Cold schema initialization has its own budget in race builds.
const historyCollectionStartupBudget = 15 * time.Second

func historyCollectionDaemonStart(t *testing.T, f activationCommandFixture, args ...string) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stdout, stderr := &output{ready: make(chan struct{})}, &output{ready: make(chan struct{})}
	done := make(chan int, 1)
	flags := append([]string{"--data-dir", f.dir, "--listen", "127.0.0.1:0"}, args...)
	go func() { done <- run(ctx, flags, stdout, stderr) }()
	ready, stopped := false, false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case code := <-done:
			if ready && (code != 0 || stderr.String() != "" || strings.Contains(stdout.String(), f.token)) {
				t.Fatalf("history daemon/owned worker failed clean shutdown, code=%d", code)
			}
		case <-time.After(8 * time.Second):
			t.Fatal("history daemon/owned worker failed to join")
		}
	}
	t.Cleanup(stop)
	select {
	case <-stdout.ready:
	case code := <-done:
		stopped = true // The result has already been joined.
		cancel()
		t.Fatalf("history daemon exited during startup, code=%d: %s", code, stderr.String())
	case <-time.After(historyCollectionStartupBudget):
		cancel()
		t.Fatal("history daemon startup deadline")
	}
	var start map[string]string
	if json.Unmarshal([]byte(stdout.String()), &start) != nil || start["instance_id"] != f.instance || start["address"] == "" {
		cancel()
		t.Fatal("history daemon lost identity")
	}
	ready = true
	return "http://" + start["address"], stop
}

func historyCollectionDaemonCounts(t *testing.T, dir string) {
	t.Helper()
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, "firecontroller.sqlite"))}
	if !strings.HasPrefix(u.Path, "/") {
		u.Path = "/" + u.Path
	}
	u.RawQuery = url.Values{"mode": {"ro"}}.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version string
	if err := db.QueryRow(`SELECT value FROM metadata WHERE key='schema:history_collection'`).Scan(&version); err != nil || version != "1" {
		t.Fatal("history schema was not installed independently of opt-in", err)
	}
	for _, table := range []string{"history_collections", "history_collection_pages", "history_collection_seen"} {
		var count int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("startup or unavailable request invented collection work", table, err)
		}
	}
}

func TestRetiredHistoryCollectionDaemonReady(t *testing.T) {
	f := historyCollectionDaemonSource(t)
	base, stop := historyCollectionDaemonStart(t, f)
	status, _ := activationHTTP(t, base, "GET", "/readyz", f.token, f.instance, f.worker, nil)
	if status != 200 {
		t.Fatal("retirement prevented readiness", status)
	}
	path := "/api/v1/projects/" + f.project + "/history/collections"
	for _, call := range []struct{ method, path string }{{"POST", path}, {"GET", path + "/history_collection_" + strings.Repeat("a", 32)}} {
		status, response := activationHTTP(t, base, call.method, call.path, f.token, f.instance, f.worker, nil)
		if status != 410 || response["error"].(map[string]any)["code"] != "feature_removed" {
			t.Fatal("retired history admitted work or omitted explanation", status)
		}
	}
	stop()
	historyCollectionDaemonCounts(t, f.dir)
}
func TestRetiredHistoryCollectionDaemonRecoveryHold(t *testing.T) {
	f := newActivationCommandFixture(t)
	var activated backup.ActivationSummary
	if json.Unmarshal(runBackupResult(t, f.args()...), &activated) != nil || !activated.ProvidersHeld {
		t.Fatal("fixture is not a genuine provider-held recovery")
	}
	before := activationWorkRows(t, f.dir)
	base, stop := historyCollectionDaemonStart(t, f, "--review-catalog", filepath.Join(f.dir, "must-not-read-catalog"), "--github-token-file", filepath.Join(f.dir, "must-not-read-token"))
	status, response := activationHTTP(t, base, "POST", "/api/v1/projects/"+f.project+"/history/collections", f.token, f.instance, f.worker, map[string]any{"pull_numbers": []int{47}})
	if status != 410 || response["error"].(map[string]any)["code"] != "feature_removed" {
		t.Fatal("provider-held retired history admitted acquisition", status)
	}
	stop()
	if after := activationWorkRows(t, f.dir); !reflect.DeepEqual(before, after) {
		t.Fatal("provider-held boot recovered or rewrote native provider work")
	}
	historyCollectionDaemonCounts(t, f.dir)
}

// Seed a legitimate historical collection and original receipt without its retired producer.
func TestRetiredHistoryCollectionPreservesQueuedRecords(t *testing.T) {
	f := historyCollectionDaemonSource(t)
	store, err := core.Open(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err = historycollect.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/projects/" + f.project + "/history/collections"
	// Use the ordinary receipt transaction with a fixed historical operation;
	// this constructs retained rows but does not register a retired API.
	req := httptest.NewRequest("POST", path, nil)
	req.SetPathValue("project_id", f.project)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("X-FC-Instance", f.instance)
	req.Header.Set("X-FC-Worker", f.worker)
	scope, err := store.Scope(req, "write")
	if err != nil {
		t.Fatal(err)
	}
	at := core.ReceiptTimestamp(time.Now())
	id := "history_collection_0123456789abcdef0123456789abcdef"
	selection := historycollect.Selection{PullNumbers: []int64{47}}
	pos, _ := json.Marshal(historycollect.Position{Resource: "pull", Page: 1})
	body, _ := json.Marshal(selection)
	_, err = store.Mutate(t.Context(), scope, core.Mutation{Operation: "history.collect", Target: "collections", Key: "retired-history-seed", Request: selection}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if _, err := tx.ExecContext(ctx, "INSERT INTO history_collections(id,project_id,repository_id,actor_id,worker_id,reader_fingerprint,selection_json,state,revision,reason,position_json,pass_number,page_count,record_count,created_at,updated_at) VALUES(?,?,?,?,?,?,?,'queued',1,'',?,1,0,0,?,?)", id, scope.ProjectID, 123, scope.PrincipalID, scope.WorkerID, strings.Repeat("a", 64), string(body), string(pos), at, at); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "history.collection_created", id, 1, struct{}{}); err != nil {
			return nil, err
		}
		return map[string]any{"id": id, "revision": 1, "state": "queued"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(db *sql.DB) string {
		var result []string
		for _, table := range []string{"history_collections", "history_collection_pages", "history_collection_seen", "receipts"} {
			rows, err := db.Query("SELECT * FROM " + table + " ORDER BY 1,2")
			if err != nil {
				t.Fatal(err)
			}
			cols, err := rows.Columns()
			if err != nil {
				rows.Close()
				t.Fatal(err)
			}
			for rows.Next() {
				vals := make([]any, len(cols))
				dest := make([]any, len(cols))
				for i := range vals {
					dest[i] = &vals[i]
				}
				if err = rows.Scan(dest...); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				b, err := json.Marshal(vals)
				if err != nil {
					rows.Close()
					t.Fatal(err)
				}
				result = append(result, table+string(b))
			}
			if err = rows.Err(); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			rows.Close()
		}
		return strings.Join(result, "\n")
	}
	before := snapshot(store.DB())
	if !strings.Contains(before, "queued") {
		t.Fatal("fixture lacks queued state")
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	base, stop := historyCollectionDaemonStart(t, f)
	status, _ := activationHTTP(t, base, "POST", path, f.token, f.instance, f.worker, map[string]any{"pull_numbers": []int{47}})
	if status != 410 {
		t.Fatal("retired history admitted new work", status)
	}
	stop()
	afterStore, err := core.Open(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer afterStore.Close()
	if after := snapshot(afterStore.DB()); after != before {
		t.Fatal("retired boot or call changed archived collection rows/receipts")
	}
}

func TestRetiredHistoryCollectionFlagCannotActivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "must-not-create")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"--data-dir", dir, "--listen", "127.0.0.1:0", "--history-collection"}, &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "history-collection") {
		t.Fatal("obsolete collection activation flag was accepted", code)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("obsolete activation flag created persistent state", err)
	}
}
