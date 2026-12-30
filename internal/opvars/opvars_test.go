package opvars_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

type fixture struct {
	t                                *testing.T
	store                            *core.Store
	mux                              *http.ServeMux
	admin, project, other            string
	reader, writer, manager, outside string
	keys                             int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = jobs.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if err = opvars.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, store: store, admin: strings.TrimSpace(string(token))}
	mux := http.NewServeMux()
	mux.Handle("/", server.New(store, server.WithRepositoryResolver(func(_ context.Context, name string) (server.RepositoryIdentity, error) {
		id := int64(1)
		if strings.HasSuffix(name, "two") {
			id = 2
		}
		return server.RepositoryIdentity{ID: id, FullName: name}, nil
	})))
	opvars.Register(mux, store)
	f.mux = mux
	f.project = f.newProject("one")
	f.other = f.newProject("two")
	f.reader = f.grant(f.project, "reader", "read")
	f.writer = f.grant(f.project, "writer", "read", "write")
	f.manager = f.grant(f.project, "manager", "manage")
	f.outside = f.grant(f.other, "outside", "read")
	return f
}

func (f *fixture) call(method, path, token string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	key := ""
	if method != http.MethodGet {
		f.keys++
		key = fmt.Sprintf("key-%d", f.keys)
	}
	return f.callKey(method, path, token, key, body)
}

func (f *fixture) callKey(method, path, token, key string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			f.t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *fixture) newProject(name string) string {
	w := f.call("POST", "/api/v1/projects", f.admin, map[string]string{"name": name, "repository": "owner/" + name})
	expect(f.t, w, 200)
	var v struct {
		ID string `json:"id"`
	}
	decode(f.t, w, &v)
	return v.ID
}

func (f *fixture) grant(project, token string, permissions ...string) string {
	sum := sha256.Sum256([]byte(token))
	w := f.call("POST", "/api/v1/projects/"+project+"/credentials", f.admin, map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "any_worker": true, "permissions": permissions})
	expect(f.t, w, 200)
	return token
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d want %d: %s", w.Code, status, w.Body.String())
	}
}

func decode(t *testing.T, w *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
		t.Fatal(err)
	}
}

func receipt(t *testing.T, w *httptest.ResponseRecorder) opvars.Receipt {
	t.Helper()
	expect(t, w, 200)
	var r opvars.Receipt
	decode(t, w, &r)
	return r
}

func TestSettingAndHistoryCursorRemainIndependentAfterAppend(t *testing.T) {
	f := setup(t)
	path := "/api/v1/projects/" + f.project + "/settings/" + settingsmodel.AutoRestack
	set := func(value any, revision int) {
		t.Helper()
		w := f.call("PUT", path, f.manager, map[string]any{"scope": "project", "value": value, "expected_revision": revision})
		if got := receipt(t, w); got.Revision != int64(revision)+1 || got.Outcome != "updated" {
			t.Fatal(got)
		}
	}
	readPage := func(cursor string) (out opvars.Page) {
		t.Helper()
		w := f.call("GET", path+"/history?scope=project&limit=1"+cursor, f.reader, nil)
		expect(t, w, 200)
		decode(t, w, &out)
		return
	}
	set("on", 0)
	set(nil, 1)
	set("on", 2)
	first := readPage("")
	if len(first.Items) != 1 || first.Items[0].Revision != 3 || !first.HasMore || first.Cursor == "" {
		t.Fatalf("expected newest retained row and continuation: %+v", first)
	}
	set("off", 3)
	w := f.call("GET", path, f.reader, nil)
	expect(t, w, 200)
	var detail settingsmodel.Detail
	decode(t, w, &detail)
	if detail.Value != "off" || detail.Scope != "project" || detail.Project.Revision != 4 {
		t.Fatalf("current read failed to see new revision: %+v", detail)
	}
	second := readPage("&cursor=" + first.Cursor)
	if len(second.Items) != 1 || second.Items[0].Revision != 2 || second.Items[0].Set || !second.HasMore || second.Cursor == "" {
		t.Fatalf("append displaced historical reset: %+v", second)
	}
	last := readPage("&cursor=" + second.Cursor)
	if len(last.Items) != 1 || last.Items[0].Revision != 1 || !last.Items[0].Set || last.Items[0].Value != "on" || last.HasMore || last.Cursor != "" {
		t.Fatalf("older value repeated, skipped, or failed to finish: %+v", last)
	}
}
